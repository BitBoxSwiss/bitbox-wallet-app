// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/btcsuite/btcd/address/v2/bech32"
)

// paymentTarget is determined offline. A nonempty host means parsing may contact a provider.
type paymentTarget struct {
	input   string
	host    string // canonical authority, including an explicit non-default port
	address string // only set when the user supplied an account at this host
}

// Only show an account if the SDK resolved that exact account segment at the approved authority.
// A plain LNURL identifies its provider, not a contact supplied by the server.
func (t paymentTarget) verifiedAddress(rawURL string) (*string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || t.host == "" || u.Host != t.host || u.User != nil {
		return nil, errLightningInvalidPaymentInput
	}
	onionHTTP := u.Scheme == "http" && strings.HasSuffix(u.Hostname(), ".onion")
	if u.Scheme != "https" && !onionHTTP {
		return nil, errLightningInvalidPaymentInput
	}
	if t.address == "" {
		return nil, nil
	}
	user, _, _ := strings.Cut(t.address, "@")
	if u.EscapedPath() != lnurlAccountPath(user) || u.RawQuery != "" || u.Fragment != "" {
		return nil, errLightningInvalidPaymentInput
	}
	return &t.address, nil
}

func paymentTargetFor(input string) (paymentTarget, error) {
	input = unwrapLightningURI(input)
	if input == "" || len(input) > maxPaymentInputBytes || !utf8.ValidString(input) {
		return paymentTarget{}, errLightningInvalidPaymentInput
	}
	lower := strings.ToLower(input)
	switch {
	case strings.HasPrefix(lower, "bitcoin:"):
		// BIP21 message and label parameters can contain @. Its payment methods are parsed offline.
		return paymentTarget{input: input}, nil
	case strings.HasPrefix(lower, "https:"), strings.HasPrefix(lower, "http:"):
		// LUD-01 fallback links contain the encoded LNURL; the outer website is not the payee.
		u, err := url.Parse(input)
		if err != nil {
			return paymentTarget{}, errLightningInvalidPaymentInput
		}
		for pair := range strings.SplitSeq(u.RawQuery, "&") {
			k, v, _ := strings.Cut(pair, "=")
			key, _ := url.QueryUnescape(k)
			if strings.EqualFold(key, "lightning") && v != "" {
				value, _ := url.QueryUnescape(v) // Invalid escapes yield an empty, invalid LNURL.
				return lnurlTarget(value)
			}
		}
		return paymentTarget{}, errLightningInvalidPaymentInput
	case strings.HasPrefix(lower, "lnurlp:"), strings.HasPrefix(lower, "lnurl1") && !strings.Contains(input, "@"):
		return lnurlTarget(input)
	case strings.HasPrefix(input, "$") && !strings.Contains(input, "@"):
		input += "@cash.app"
	case !strings.Contains(input, "@"):
		// Only bare encodings (invoices, on-chain addresses, etc.) are passed through. In
		// particular don't delegate unsupported LNURL schemes to the network-capable SDK parser.
		if strings.Contains(input, ":") {
			return paymentTarget{}, errLightningInvalidPaymentInput
		}
		return paymentTarget{input: input}, nil
	}
	address, err := normalizeLightningAddress(input)
	if err != nil {
		return paymentTarget{}, errLightningInvalidPaymentInput
	}
	address = recipientLower(address)
	user, host, _ := strings.Cut(address, "@")
	if !validLookupHost(host) {
		return paymentTarget{}, errLightningInvalidPaymentInput
	}
	target := paymentTarget{input: address, host: host, address: address}
	// The native address parser preserves BIP353 fallback, but doesn't recognize LUD-16 tags
	// and other provider-supported username punctuation. Use an explicit pay URL for those.
	if strings.ContainsFunc(user, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '.' && r != '-' && r != '_'
	}) {
		target.input = "lnurlp://" + host + lnurlAccountPath(user)
	}
	return target, nil
}

// Reject private IP literals and legacy numeric spellings that Rust's URL parser would reinterpret.
// DNS resolution itself stays with the configured SDK transport (including its proxy).
func validLookupHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && isPublicContactAddressIP(ip)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if hex, ok := strings.CutPrefix(last, "0x"); ok {
		return strings.Trim(hex, "0123456789abcdef") != ""
	}
	return strings.Trim(last, "0123456789") != ""
}

// Accept either LNURL encoding and hand the SDK a LUD-17 pay URL with the validated authority.
func lnurlTarget(raw string) (paymentTarget, error) {
	if !strings.HasPrefix(strings.ToLower(raw), "lnurlp:") {
		hrp, words, version, err := bech32.DecodeNoLimitWithVersion(raw)
		if err != nil || hrp != "lnurl" || version != bech32.Version0 {
			return paymentTarget{}, errLightningInvalidPaymentInput
		}
		data, err := bech32.ConvertBits(words, 5, 8, false)
		if err != nil || !utf8.Valid(data) {
			return paymentTarget{}, errLightningInvalidPaymentInput
		}
		raw = string(data)
	}
	scheme, rest, _ := strings.Cut(raw, ":")
	if strings.EqualFold(scheme, "lnurlp") {
		raw = "https://" + strings.TrimPrefix(rest, "//")
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Fragment != "" || strings.Contains(raw, "\\") ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return paymentTarget{}, errLightningInvalidPaymentInput
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String()
	} else {
		host, err = recipientDomain(host)
		if err != nil {
			return paymentTarget{}, errLightningInvalidPaymentInput
		}
	}
	if !validLookupHost(host) {
		return paymentTarget{}, errLightningInvalidPaymentInput
	}
	onion := strings.HasSuffix(host, ".onion")
	if u.Scheme == "http" && !onion {
		return paymentTarget{}, errLightningInvalidPaymentInput
	}
	port := u.Port()
	u.Host = host
	if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return paymentTarget{}, errLightningInvalidPaymentInput
		}
		defaultPort := !onion && n == 443 || onion && n == 80
		if !defaultPort {
			u.Host = net.JoinHostPort(host, strconv.FormatUint(n, 10))
		}
	}
	u.Scheme = "lnurlp"
	return paymentTarget{input: u.String(), host: u.Host}, nil
}
