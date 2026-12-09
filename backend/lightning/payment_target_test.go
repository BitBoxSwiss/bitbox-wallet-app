// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"testing"

	"github.com/btcsuite/btcd/address/v2/bech32"
	"github.com/stretchr/testify/require"
)

// Only inputs that require provider resolution have a lookup host, including LUD-01 wrappers.
func TestPaymentLookupTargets(t *testing.T) {
	endpoint := "https://example.com/pay?email=alice@example.net"
	const payURL = "lnurlp://example.com/pay?email=alice@example.net"
	encoded, err := bech32.EncodeFromBase256("lnurl", []byte(endpoint))
	require.NoError(t, err)
	for input, expected := range map[string]paymentTarget{
		"LIGHTNING://₿Alice@İ.example":               {"alice@xn--i-9bb.example", "xn--i-9bb.example", "alice@xn--i-9bb.example"},
		"$Alice42":                                   {"alice42@cash.app", "cash.app", "alice42@cash.app"},
		"$Alice42@cash.app":                          {"alice42@cash.app", "cash.app", "alice42@cash.app"},
		"bitcoin:bc1q?message=alice@example.com":     {input: "bitcoin:bc1q?message=alice@example.com"},
		testP2WPKHAddress:                            {input: testP2WPKHAddress},
		encoded:                                      {input: payURL, host: "example.com"},
		"lightning:" + payURL:                        {input: payURL, host: "example.com"},
		"https://shop.example/?lightning=" + encoded: {input: payURL, host: "example.com"},
	} {
		target, err := paymentTargetFor(input)
		require.NoError(t, err, input)
		require.Equal(t, expected, target, input)
	}
}

// An address with a tag uses one escaped account segment. Review must match that exact account and host.
func TestTaggedPaymentIdentity(t *testing.T) {
	input := "Alice+tips/wallet@EXAMPLE.COM"
	wantURL := "https://example.com/.well-known/lnurlp/alice+tips%2Fwallet"
	target, err := paymentTargetFor(input)
	require.NoError(t, err)
	require.Equal(t, "lnurlp://example.com/.well-known/lnurlp/alice+tips%2Fwallet", target.input)
	address, err := target.verifiedAddress(wantURL)
	require.NoError(t, err)
	require.Equal(t, "alice+tips/wallet@example.com", *address)
	for _, other := range []string{"https://example.net/.well-known/lnurlp/alice+tips%2Fwallet", "https://example.com/.well-known/lnurlp/alice", "https://example.com/.well-known/lnurlp/alice+tips/wallet"} {
		_, err := target.verifiedAddress(other)
		require.ErrorIs(t, err, errLightningInvalidPaymentInput)
	}
}

// URLs use the same authority for consent and resolution, including canonical default ports.
func TestLNURLAuthority(t *testing.T) {
	for raw, authority := range map[string]string{
		"lnurlp:example.com:0443/pay":   "example.com",
		"lnurlp://example.com:8443/pay": "example.com:8443",
		"lnurlp://example.onion:80/pay": "example.onion",
	} {
		target, err := paymentTargetFor(raw)
		require.NoError(t, err)
		require.Equal(t, authority, target.host)
	}
	for _, raw := range []string{"lnurlp://localhost/pay", "lnurlp://example.com:65536/pay", "lnurlp://alice@example.com/pay"} {
		_, err := paymentTargetFor(raw)
		require.ErrorIs(t, err, errLightningInvalidPaymentInput)
	}
}
