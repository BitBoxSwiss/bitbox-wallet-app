// SPDX-License-Identifier: Apache-2.0

package lightning

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	utilconfig "github.com/BitBoxSwiss/bitbox-wallet-app/util/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/google/uuid"
)

// Contact error codes identify invalid addresses, lookup failures, duplicates and missing contacts.
const (
	ErrContactInvalidAddress      errp.ErrorCode = "lightningContactInvalidAddress"
	ErrContactAddressLookupFailed errp.ErrorCode = "lightningContactAddressLookupFailed"
	ErrContactAddressNotFound     errp.ErrorCode = "lightningContactAddressNotFound"
	ErrContactDuplicate           errp.ErrorCode = "lightningContactDuplicate"
	ErrContactNotFound            errp.ErrorCode = "lightningContactNotFound"
)

// Contact is a locally stored Lightning address and optional display name.
type Contact struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"`
}

// ContactList contains the contacts and the contact matching a requested address.
type ContactList struct {
	Contacts          []Contact `json:"contacts"`
	MatchingContactID *string   `json:"matchingContactID"`
}

// Contacts stores app-wide contacts independently of any Lightning wallet or SDK connection.
type Contacts struct {
	mu   sync.Mutex
	file contactsFile
}

type contactsFile interface {
	ReadJSON(interface{}) error
	WriteJSON(interface{}) error
}

type atomicJSONFile struct {
	*utilconfig.File
}

// WriteJSON replaces the file after the complete JSON is flushed and closed.
func (file atomicJSONFile) WriteJSON(object interface{}) error {
	dir := filepath.Dir(file.Path())
	if err := utilconfig.EnsurePrivateDir(dir); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(file.Path())+"-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
	}()
	if err := json.NewEncoder(temp).Encode(object); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), file.Path())
}

// NewContacts creates a persistent store in the given directory. Files are loaded on demand.
func NewContacts(contactsDirectoryPath string) *Contacts {
	return &Contacts{file: atomicJSONFile{File: utilconfig.NewFile(contactsDirectoryPath, "lightning-contacts.json")}}
}

func (contacts *Contacts) read() ([]Contact, error) {
	var result []Contact
	if err := contacts.file.ReadJSON(&result); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if result == nil {
		result = []Contact{}
	}
	return result, nil
}

func contactName(contact Contact) string {
	if contact.Name != "" {
		return contact.Name
	}
	return contact.Address
}

// Compare the lookup identities, including contacts stored with a Unicode domain or ₿ prefix.
func contactIdentity(address string) string {
	address, err := normalizeLightningAddress(address)
	if err != nil {
		return ""
	}
	return recipientLower(address)
}

// List returns a sorted snapshot and optionally matches an address, ignoring casing.
func (contacts *Contacts) List(address string) (*ContactList, error) {
	contacts.mu.Lock()
	defer contacts.mu.Unlock()
	entries, err := contacts.read()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(entries, func(a, b Contact) int {
		left, right := strings.ToLower(contactName(a)), strings.ToLower(contactName(b))
		if cmp := strings.Compare(left, right); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Address, b.Address)
	})
	result := &ContactList{Contacts: entries}
	identity := contactIdentity(address)
	if identity == "" {
		return result, nil
	}
	for _, contact := range entries {
		if contactIdentity(contact.Address) == identity {
			result.MatchingContactID = &contact.ID
			break
		}
	}
	return result, nil
}

func isPublicContactAddressIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() {
		return false
	}
	if ip.Is6() {
		// NAT64 destinations must also contain a public IPv4 address.
		if netip.MustParsePrefix("64:ff9b::/96").Contains(ip) {
			bytes := ip.As16()
			return isPublicContactAddressIP(netip.AddrFrom4([4]byte{bytes[12], bytes[13], bytes[14], bytes[15]}))
		}
		if !netip.MustParsePrefix("2000::/3").Contains(ip) {
			return false
		}
	}
	for _, network := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		if netip.MustParsePrefix(network).Contains(ip) {
			return false
		}
	}
	return true
}

// contactAddressDialControl checks the resolved socket address, avoiding a second DNS lookup.
func contactAddressDialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !isPublicContactAddressIP(ip) {
		return errp.New("contact lookup destination is not public")
	}
	return nil
}

// validateContactAddress rejects HTTP 404 as not found and provider errors as lookup failures.
// Inconclusive lookups, including redirects, do not prevent saving a contact.
func (lightning *Lightning) validateContactAddress(address string) error {
	// Skip SOCKS lookups because checking the resolved destination locally would leak DNS.
	if lightning.socksProxy.GetProxyAddress() != "" {
		return nil
	}
	username, domain, _ := strings.Cut(recipientLower(address), "@")
	endpoint := url.URL{Scheme: "https", Host: domain}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String()+lnurlAccountPath(username), nil)
	if err != nil {
		return nil
	}
	client := *lightning.httpClient
	host := request.URL.Hostname()
	// Skip hosts whose transport normalization could change the checked destination.
	if strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return nil
	}
	host = strings.TrimSuffix(host, ".")
	if strings.HasSuffix(host, ".onion") {
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil && !isPublicContactAddressIP(ip) {
		return nil
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	if transport, ok := transport.(*http.Transport); ok {
		if proxy := transport.Proxy; proxy != nil {
			proxyURL, err := proxy(request)
			if err != nil || proxyURL != nil {
				return nil
			}
		}
		transport := transport.Clone()
		transport.Proxy = nil
		transport.DialContext = (&net.Dialer{Control: contactAddressDialControl}).DialContext
		transport.DialTLS = nil //nolint:staticcheck // Legacy TLS dialers must not bypass the destination check.
		transport.DialTLSContext = nil
		client.Transport = transport
		defer transport.CloseIdleConnections()
	}
	response, err := client.Do(request)
	if err != nil {
		return nil
	}
	defer func() {
		_ = response.Body.Close()
	}()
	// Redirects are inconclusive, even if their response body contains a provider error.
	if response.StatusCode >= http.StatusMultipleChoices && response.StatusCode < http.StatusBadRequest {
		return nil
	}
	if response.StatusCode == http.StatusNotFound {
		return ErrContactAddressNotFound
	}
	// Read one byte past the 64 KiB limit to detect oversized responses.
	body, err := io.ReadAll(io.LimitReader(response.Body, 64*1024+1))
	if err != nil || len(body) > 64*1024 {
		return nil
	}
	var result struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &result) == nil && strings.EqualFold(result.Status, "ERROR") {
		return ErrContactAddressLookupFailed
	}
	return nil
}

// SaveContact checks new or changed addresses before saving a contact.
func (lightning *Lightning) SaveContact(contact Contact) (*Contact, error) {
	// Skip the optional lookup for an internationalized host even when storing its ASCII form.
	_, domain, _ := strings.Cut(strings.TrimSpace(contact.Address), "@")
	if strings.ContainsFunc(domain, func(r rune) bool { return r > unicode.MaxASCII }) {
		return lightning.contacts.Save(contact)
	}
	return lightning.contacts.save(contact, lightning.validateContactAddress)
}

// Save creates a contact when ID is empty, or updates an existing contact.
func (contacts *Contacts) Save(contact Contact) (*Contact, error) {
	return contacts.save(contact, nil)
}

func (contacts *Contacts) save(contact Contact, validateAddress func(string) error) (*Contact, error) {
	address, err := normalizeLightningAddress(contact.Address)
	if err != nil {
		return nil, ErrContactInvalidAddress
	}
	contact.Address = address
	contact.Name = strings.TrimSpace(contact.Name)
	contacts.mu.Lock()
	defer contacts.mu.Unlock()
	entries, err := contacts.read()
	if err != nil {
		return nil, err
	}
	index := -1
	identity := recipientLower(address)
	for i, entry := range entries {
		if contact.ID != "" && entry.ID == contact.ID {
			index = i
			continue
		}
		if contactIdentity(entry.Address) == identity {
			return nil, ErrContactDuplicate
		}
	}
	if contact.ID != "" && index == -1 {
		return nil, ErrContactNotFound
	}
	if validateAddress != nil && (index == -1 || contactIdentity(entries[index].Address) != identity) {
		if err := validateAddress(contact.Address); err != nil {
			return nil, err
		}
	}
	if contact.ID == "" {
		contact.ID = uuid.NewString()
		entries = append(entries, contact)
	} else {
		entries[index] = contact
	}
	if err := contacts.file.WriteJSON(entries); err != nil {
		return nil, err
	}
	return &contact, nil
}

// Delete removes an existing contact from persistent storage.
func (contacts *Contacts) Delete(id string) error {
	contacts.mu.Lock()
	defer contacts.mu.Unlock()
	entries, err := contacts.read()
	if err != nil {
		return err
	}
	index := slices.IndexFunc(entries, func(contact Contact) bool {
		return contact.ID == id
	})
	if index == -1 {
		return ErrContactNotFound
	}

	return contacts.file.WriteJSON(slices.Delete(entries, index, index+1))
}
