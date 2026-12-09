// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Normalize lookup hosts without losing username punctuation, IDNs or BIP353 DNS names.
func TestNormalizeLightningAddress(t *testing.T) {
	for input, want := range map[string]string{
		"Alice@EXAMPLE.COM":                   "Alice@example.com",
		"!#$%&'*+-/=?^_`{|}~@example.com":     "!#$%&'*+-/=?^_`{|}~@example.com",
		"alïce+wallet@sub-domain.example.com": "alïce+wallet@sub-domain.example.com",
		"alice@service.onion":                 "alice@service.onion",
		"alice@xn--bcher-kva.example":         "alice@xn--bcher-kva.example",
		"Alice@BÜCHER.example":                "Alice@xn--bcher-kva.example",
		"alice@bu\u0308cher.example":          "alice@xn--bcher-kva.example",
		"用户@例子。测试":                            "用户@xn--fsqu00a.xn--0zwm56d",
		"alice@İ.example":                     "alice@xn--i-9bb.example",
		"alice@نامه\u200cای.example":          "alice@xn--mgba3gch31f060k.example",
		"₿a.b_c@dns_name.example":             "a.b_c@dns_name.example",
		"$Alice42@cash.app":                   "Alice42@cash.app",
	} {
		got, err := normalizeLightningAddress(input)
		require.NoError(t, err, input)
		require.Equal(t, want, got, input)
	}
}

// Reject ambiguous accounts, URL syntax in hosts, invisible padding and invalid DNS labels.
func TestNormalizeLightningAddressInvalid(t *testing.T) {
	for _, input := range []string{
		"", "alice.example.com", "@example.com", "alice@", "Alice <alice@example.com>",
		"\"alice\"@example.com", "alice(comment)@example.com", ".alice@example.com", "alice.@example.com",
		"alice..smith@example.com", "alice smith@example.com", "alice\u2800@example.com", "$123@cash.app",
		"alice@example", "alice@example..com", "alice@example.com.", "alice@example.com@other.example",
		"alice@user:password@example.com", "alice@example.com/other", "alice@example.com?user=other",
		"alice@example.com#other", "alice@exam%70le.com", "alice@example.com/%2e%2e/other",
		"alice@example.com\\", "alice@example.com:443", "alice@exam^ple.com", "alice@exam|ple.com",
		"alice@" + strings.Repeat("a", 64) + ".com", "alice@exam\u200cple.com",
		"alice@example .com", "alice@example\u00a0.com", "alice@example\u2007.com", "alice@example\u2800.com",
		"alice@example\u200b.com", "alice@example\x00.com", "alice@example\x7f.com", "alice@example\u202e.com",
		"alice@example\u3164.com", "alice@example\u034f.com", "alice@example\ufe0f.com",
	} {
		_, err := normalizeLightningAddress(input)
		require.ErrorIs(t, err, errInvalidLightningAddress, strconv.QuoteToASCII(input))
	}
}
