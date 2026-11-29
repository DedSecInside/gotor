package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/DedSecInside/gotor/v4/internal/crawl"
)

type JobStatus string

const (
	JobQueued    JobStatus = "queued"
	JobRunning   JobStatus = "running"
	JobCompleted JobStatus = "completed"
	JobFailed    JobStatus = "failed"
	JobCancelled JobStatus = "cancelled"
)

// Job is the public snapshot returned by the job-control API.
type Job struct {
	ID          string        `json:"id"`
	Status      JobStatus     `json:"status"`
	Request     crawl.Request `json:"request"`
	CreatedAt   time.Time     `json:"createdAt"`
	StartedAt   *time.Time    `json:"startedAt,omitempty"`
	CompletedAt *time.Time    `json:"completedAt,omitempty"`
	Report      *crawl.Report `json:"report,omitempty"`
	Error       string        `json:"error,omitempty"`
}

type managedJob struct {
	job    Job
	expiry *time.Timer
	cancel context.CancelFunc
}

const (
	maxActiveJobs   = 2
	maxRetainedJobs = 16
	maxReportBytes  = 8 << 20
	reportTTL       = 15 * time.Minute
)

var errCapacity = errors.New("active job limit reached")

// JobManager owns crawl lifecycles independently of HTTP request lifetimes.
type JobManager struct {
	ttl  time.Duration
	mu   sync.RWMutex
	jobs map[string]*managedJob
}

func NewJobManager() *JobManager {
	return &JobManager{ttl: reportTTL, jobs: make(map[string]*managedJob)}
}

func newJobID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func (m *JobManager) Start(request crawl.Request) (Job, error) {
	if request.SOCKS5Host == "" {
		request.SOCKS5Host = "127.0.0.1"
	}
	if request.SOCKS5Port == 0 {
		request.SOCKS5Port = 9050
	}
	if err := request.Validate(); err != nil {
		return Job{}, err
	}
	switch {
	case request.Workers < 0 || request.Workers > 16:
		return Job{}, errors.New("workers must be between 0 and 16")
	case request.QueueSize < 0 || request.QueueSize > 2048:
		return Job{}, errors.New("queueSize must be between 0 and 2048")
	case request.MaxResponseBytes < 0 || request.MaxResponseBytes > 5<<20:
		return Job{}, errors.New("maxResponseBytes must be between 0 and 5242880")
	case request.PerHostParallel > 16 || request.PerHostDelayMS > 60000:
		return Job{}, errors.New("per-host limits exceed 16 connections or 60000 ms")
	case request.Burst < 0 || request.Burst > 100 || request.RequestsPerSecond < 0 || request.RequestsPerSecond > 100:
		return Job{}, errors.New("rate and burst must be between 0 and 100")
	case len(request.URL) > 8192:
		return Job{}, errors.New("seed URL exceeds 8192 bytes")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	active := 0
	for _, state := range m.jobs {
		if state.job.CompletedAt == nil {
			active++
		}
	}
	if active >= maxActiveJobs {
		return Job{}, errCapacity
	}
	id, err := newJobID()
	if err != nil {
		return Job{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	state := &managedJob{
		job: Job{
			ID:        id,
			Status:    JobQueued,
			Request:   request,
			CreatedAt: time.Now().UTC(),
		},
		cancel: cancel,
	}

	m.jobs[id] = state

	snapshot := state.job
	go m.run(ctx, id)
	return snapshot, nil
}

func (m *JobManager) run(ctx context.Context, id string) {
	startedAt := time.Now().UTC()
	m.mu.Lock()
	state, ok := m.jobs[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	if state.job.Status != JobCancelled {
		state.job.Status = JobRunning
	}
	state.job.StartedAt = &startedAt
	request := state.job.Request
	m.mu.Unlock()

	report, err := crawl.ExecuteLimited(ctx, request, 1024, maxReportBytes)
	state.cancel()
	encoded, encodeErr := json.Marshal(report)
	completedAt := time.Now().UTC()

	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok = m.jobs[id]
	if !ok {
		return
	}
	state.job.CompletedAt = &completedAt
	if encodeErr != nil || len(encoded) > maxReportBytes {
		err = errors.New("report size limit reached")
	} else {
		state.job.Report = &report
	}
	switch {
	case state.job.Status == JobCancelled || errors.Is(err, context.Canceled):
		state.job.Status = JobCancelled
	case err != nil:
		state.job.Status = JobFailed
		state.job.Error = err.Error()
	default:
		state.job.Status = JobCompleted
	}
	state.expiry = time.AfterFunc(m.ttl, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.jobs, id)
	})
	retained := 0
	var oldest *managedJob
	for _, candidate := range m.jobs {
		if candidate.job.CompletedAt == nil {
			continue
		}
		retained++
		if oldest == nil || candidate.job.CompletedAt.Before(*oldest.job.CompletedAt) {
			oldest = candidate
		}
	}
	if retained > maxRetainedJobs {
		oldest.expiry.Stop()
		delete(m.jobs, oldest.job.ID)
	}
}

func (m *JobManager) Get(id string) (Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return state.job, true
}

func (m *JobManager) Cancel(id string) (Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	switch state.job.Status {
	case JobQueued, JobRunning:
		state.job.Status = JobCancelled
		state.cancel()
	}
	return state.job, true
}

func (m *JobManager) CancelAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, state := range m.jobs {
		switch state.job.Status {
		case JobQueued, JobRunning:
			state.job.Status = JobCancelled
			state.cancel()
		}
	}
}
