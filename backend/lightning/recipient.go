// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"golang.org/x/net/idna"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

var errInvalidLightningAddress = errp.New("invalid Lightning address")

// Use lookup mappings and ContextJ checks for IDNs, but allow underscores in BIP353 DNS names.
var recipientIDNA = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true),
	idna.CheckHyphens(false), idna.StrictDomainName(false))

// Cash App permits ASCII letters and digits with at least one letter.
var cashTagUsername = regexp.MustCompile(`^[0-9]*[A-Za-z][A-Za-z0-9]*$`)

// Breez uses full Unicode lowercasing, which can expand a single character (e.g. İ).
func recipientLower(s string) string { return cases.Lower(language.Und).String(s) }

// The account must occupy exactly one segment in both provider lookups and payment reviews.
func lnurlAccountPath(username string) string {
	return "/.well-known/lnurlp/" + url.PathEscape(username)
}

func invisibleRecipientRune(r rune) bool {
	// Braille pattern blank is a symbol even though it renders as whitespace.
	return r == '\u2800' || unicode.IsSpace(r) || unicode.IsControl(r) ||
		unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

func recipientDomain(domain string) (string, error) {
	if strings.ContainsFunc(domain, func(r rune) bool {
		// IDNA validates joiners in context; they are significant in some scripts.
		return r != '\u200c' && r != '\u200d' && invisibleRecipientRune(r)
	}) {
		return "", errInvalidLightningAddress
	}
	host, err := recipientIDNA.ToASCII(recipientLower(domain))
	if err != nil || host == "" || strings.HasSuffix(host, ".") || strings.ContainsFunc(host, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789.-_", r)
	}) {
		return "", errInvalidLightningAddress
	}
	return host, nil
}

func normalizeLightningAddress(address string) (string, error) {
	address = strings.TrimPrefix(strings.TrimSpace(address), "₿")
	local, domain, ok := strings.Cut(address, "@")
	if !ok || !utf8.ValidString(address) || local == "" || strings.ContainsAny(local, "<>\"()[]:;,\\") ||
		strings.ContainsFunc(local, invisibleRecipientRune) {
		return "", errInvalidLightningAddress
	}
	host, err := recipientDomain(domain)
	if err != nil || !strings.Contains(host, ".") {
		return "", errInvalidLightningAddress
	}
	// A leading $ denotes a Cash App cashtag in the SDK, not part of the LNURL account name.
	if strings.HasPrefix(local, "$") {
		local = local[1:]
		if host != "cash.app" || len(local) > 20 || !cashTagUsername.MatchString(local) {
			return "", errInvalidLightningAddress
		}
	}
	// Preserve the username's casing for contacts, but require a single, unquoted address.
	address = local + "@" + host
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Address != address {
		return "", errInvalidLightningAddress
	}
	return address, nil
}
