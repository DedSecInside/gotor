package parse

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestExtractPageMetaIncludesContactsAndLanguage(t *testing.T) {
	t.Parallel()
	document, err := html.Parse(strings.NewReader(`
		<html lang="EN-US">
			<head>
				<title>Example</title>
				<meta name="description" content="A test page">
			</head>
			<body>
				<a href="mailto:hello@example.com?subject=Hi">Email</a>
				<a href="mailto:hello@example.com">Duplicate email</a>
				<a href="tel:+1-202-555-0100">Call</a>
			</body>
		</html>
	`))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://example.com")
	response := &http.Response{
		StatusCode:    http.StatusOK,
		ContentLength: 42,
		Header:        http.Header{"Content-Type": []string{"text/html"}},
	}

	metadata := ExtractPageMeta(response, base, document)
	if metadata.Title != "Example" {
		t.Fatalf("expected title Example, got %q", metadata.Title)
	}
	if metadata.Lang != "en-us" {
		t.Fatalf("expected normalized language, got %q", metadata.Lang)
	}
	if len(metadata.Emails) != 1 || metadata.Emails[0] != "hello@example.com" {
		t.Fatalf("unexpected emails: %#v", metadata.Emails)
	}
	if len(metadata.PhoneNumbers) != 1 || metadata.PhoneNumbers[0] != "+1-202-555-0100" {
		t.Fatalf("unexpected phone numbers: %#v", metadata.PhoneNumbers)
	}
}

func TestExtractPageMetaIncludesPaymentLinkAddresses(t *testing.T) {
	t.Parallel()
	const (
		nanoAddress    = "nano_3t6k35gi95xu6tergt6p69ck76ogmitsa8mnijtpxm9fkcm736xtoncuohr3"
		bitcoinAddress = "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq"
		moneroAddress  = "4AdUndXHHZ6cfufTMvppY6JwXNouMBzSkbLYfpAV5Usx3skxNgYeYTRj5UzqtReoS44qo9mtmXCqY45DJ852K5Jv2684Rge"
		etherAddress   = "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359"
		tokenContract  = "0x89d24A6b4CcB1B6fAA2625fE562bDD9a23260359"
		tokenReceiver  = "0x8e23Ee67d1332aD560396262C48ffbB01f93d052"
	)
	document, err := html.Parse(strings.NewReader(`
		<html>
			<body>
				<a href="nano:` + nanoAddress + `?amount=1000000000000000000000000000000">Pay with Nano</a>
				<a href="NANO:` + nanoAddress + `">Same address, other case of scheme</a>
				<a href="bitcoin:` + bitcoinAddress + `?amount=0.001&label=Donation">Bitcoin</a>
				<a href="monero:` + moneroAddress + `?tx_amount=1">Monero</a>
				<a href="ethereum:pay-` + etherAddress + `@1?value=1">Ether</a>
				<a href="ethereum:` + tokenContract + `@1/transfer?address=` + tokenReceiver + `&uint256=1">Token: the wallet is the address parameter</a>
				<a href="ethereum:` + tokenContract + `/transfer?uint256=1">Token transfer without a receiver</a>
				<a href="ethereum:` + tokenContract + `/approve?address=` + tokenReceiver + `&uint256=1">Not a payment</a>
				<a href="bitcoin:?lightning=lnbc1">No address</a>
				<a href="nano:<script>">Not an address</a>
				<a href="javascript:alert(1)">Not a payment link</a>
				<a href="https://example.com/nano:x">Not a payment link either</a>
			</body>
		</html>
	`))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://example.com")
	metadata := ExtractPageMeta(&http.Response{StatusCode: http.StatusOK, Header: http.Header{}}, base, document)

	expected := map[string][]string{
		"nano":     {nanoAddress},
		"bitcoin":  {bitcoinAddress},
		"monero":   {moneroAddress},
		"ethereum": {tokenReceiver, etherAddress},
	}
	if len(metadata.CryptoAddresses) != len(expected) {
		t.Fatalf("unexpected crypto addresses: %#v", metadata.CryptoAddresses)
	}
	for scheme, addresses := range expected {
		got := metadata.CryptoAddresses[scheme]
		if !reflect.DeepEqual(got, addresses) {
			t.Fatalf("unexpected %s addresses: %#v", scheme, got)
		}
	}
	if !strings.Contains(metadata.String(), `"cryptoAddresses"`) {
		t.Fatalf("crypto addresses missing from the JSON report: %s", metadata.String())
	}
}

func TestExtractPageMetaOmitsCryptoAddressesWithoutPaymentLinks(t *testing.T) {
	t.Parallel()
	document, err := html.Parse(strings.NewReader(`<html><body><a href="https://example.com">Home</a></body></html>`))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://example.com")
	metadata := ExtractPageMeta(&http.Response{StatusCode: http.StatusOK, Header: http.Header{}}, base, document)
	if metadata.CryptoAddresses != nil {
		t.Fatalf("expected no crypto addresses, got %#v", metadata.CryptoAddresses)
	}
	if strings.Contains(metadata.String(), "cryptoAddresses") {
		t.Fatalf("empty crypto addresses should be omitted: %s", metadata.String())
	}
}

func TestPaymentAddressNormalizesLinks(t *testing.T) {
	t.Parallel()
	const (
		bitcoin  = "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq"
		litecoin = "ltc1qw508d6qejxtdg4y5r3zarvary0c5xw7kgmn4n9"
		base58   = "1BVBMSEYSTWETQTFN5AU4M4GFG7XJANVN2"
		token    = "0x89d24A6b4CcB1B6fAA2625fE562bDD9a23260359"
		wallet   = "0x8e23Ee67d1332aD560396262C48ffbB01f93d052"
	)
	for href, want := range map[string]string{
		"BITCOIN:" + strings.ToUpper(bitcoin):                           bitcoin,
		"litecoin:" + strings.ToUpper(litecoin):                         litecoin,
		"bitcoin:" + base58:                                             base58,
		"ethereum:" + wallet:                                            wallet,
		"bitcoin:" + bitcoin + "#donate":                                bitcoin,
		"bitcoin:" + bitcoin + "/":                                      bitcoin,
		"bitcoin:" + bitcoin + "/?amount=1":                             bitcoin,
		"bitcoin:" + bitcoin + "?amount=1#x":                            bitcoin,
		"ethereum:" + wallet + "@1/":                                    wallet,
		"ethereum:" + token + "/transfer?address=" + wallet + "#donate": wallet,
		"ethereum:" + token + "/transfer/?address=" + wallet:            wallet,
	} {
		_, got, ok := paymentAddress(href)
		if !ok || got != want {
			t.Errorf("paymentAddress(%q) = %q, %v; want %q", href, got, ok, want)
		}
	}
}
