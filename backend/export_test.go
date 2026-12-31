// SPDX-License-Identifier: Apache-2.0

package backend

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts"
	accountsmock "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/mocks"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/notes"
	accountsTypes "github.com/BitBoxSwiss/bitbox-wallet-app/backend/accounts/types"
	utilconfig "github.com/BitBoxSwiss/bitbox-wallet-app/util/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/stretchr/testify/require"
)

type fileExportEnvironment struct {
	environment
	filename string
}

func (e fileExportEnvironment) GetSaveFilename(string) string {
	return e.filename
}

type documentEnvironment struct {
	environment
	name string
	doc  io.WriteCloser
	err  error
}

func (e *documentEnvironment) CreateDocument(name string) (io.WriteCloser, error) {
	e.name = name
	return e.doc, e.err
}

func (*documentEnvironment) GetSaveFilename(string) string {
	panic("document exports must not request a staging path")
}

func (*documentEnvironment) SystemOpen(string) error {
	panic("document exports must not open a second picker")
}

type testDocument struct {
	bytes.Buffer
	writeErr error
	closeErr error
	closed   bool
}

func (d *testDocument) Write(p []byte) (int, error) {
	if d.writeErr != nil {
		return 0, d.writeErr
	}
	return d.Buffer.Write(p)
}

func (d *testDocument) Close() error {
	d.closed = true
	return d.closeErr
}

// All four exporters must use the document picker directly, preserve the suggested
// name and retain their cancellation semantics. No exporter may reopen a saved file.
func TestDocumentExports(t *testing.T) {
	b := newBackend(t, testnetDisabled, regtestDisabled)
	defer b.Close()
	env := &documentEnvironment{}
	b.environment = env
	b.registerKeystore(makeBitBox02BTCOnly())
	const code accountsTypes.Code = "v0-55555555-btc-0"
	account := b.Accounts().lookup(code).Account
	base := accounts.NewBaseAccount(account.Config(), account.Coin(), b.log)
	labels, err := notes.LoadNotes(filepath.Join(t.TempDir(), "notes.json"))
	require.NoError(t, err)
	account.(*accountsmock.InterfaceMock).NotesFunc = func() *notes.Notes { return labels }

	statement := func() error {
		return b.ExportBalanceStatement([]accountsTypes.Code{code}, time.Now(), nil)
	}
	require.ErrorIs(t, statement(), errp.ErrUserAbort)
	require.Regexp(t, `^[\d-]+-at-[\d-]+-balance-statement\.pdf$`, env.name)
	require.ErrorIs(t, base.ExportCSV(nil), errp.ErrUserAbort)
	require.Regexp(t, `^[\d-]+-at-[\d-]+-v0-55555555-btc-0-export\.csv$`, env.name)
	require.ErrorIs(t, b.ExportNotes(), errp.ErrUserAbort)
	require.Regexp(t, `^[\d-]+-at-[\d-]+-notes\.jsonl$`, env.name)
	require.NoError(t, b.ExportLogs())
	require.Regexp(t, `^[\d-]+-at-[\d-]+-log\.txt$`, env.name)

	pdf := &testDocument{}
	env.doc = pdf
	require.NoError(t, statement())
	require.True(t, pdf.closed)
	require.True(t, bytes.HasPrefix(pdf.Bytes(), []byte("%PDF-")))
	contents := bytes.Clone(pdf.Bytes())
	csv := &testDocument{}
	env.doc = csv
	require.NoError(t, base.ExportCSV(nil))
	require.True(t, csv.closed)
	require.Contains(t, csv.String(), "Transaction ID")
	jsonl := &testDocument{}
	env.doc = jsonl
	require.NoError(t, b.ExportNotes())
	require.True(t, jsonl.closed)
	require.Contains(t, jsonl.String(), string(code))
	logs := &testDocument{}
	env.doc = logs
	logPath := filepath.Join(b.arguments.MainDirectoryPath(), "log.txt")
	require.NoError(t, os.WriteFile(logPath, []byte("test log"), 0600))
	require.NoError(t, b.ExportLogs())
	require.True(t, logs.closed)
	require.Equal(t, "----- log.txt -----\ntest log", logs.String())
	require.Equal(t, contents, pdf.Bytes())
}

// Always close a failed write and preserve its error. Also surface failures reported only on close.
func TestDocumentExportFailures(t *testing.T) {
	b := newBackend(t, testnetDisabled, regtestDisabled)
	defer b.Close()
	env := &documentEnvironment{err: io.ErrUnexpectedEOF}
	b.environment = env
	require.ErrorIs(t, b.ExportLogs(), io.ErrUnexpectedEOF)

	doc := &testDocument{writeErr: io.ErrShortWrite, closeErr: io.ErrClosedPipe}
	env.err, env.doc = nil, doc
	base := accounts.NewBaseAccount(&accounts.AccountConfig{ExportEnvironment: env}, nil, b.log)
	require.ErrorIs(t, base.ExportCSV(nil), io.ErrShortWrite)
	require.True(t, doc.closed)
	doc = &testDocument{closeErr: io.ErrClosedPipe}
	env.doc = doc
	require.ErrorIs(t, b.ExportNotes(), io.ErrClosedPipe)
	require.True(t, doc.closed)
}

func TestExportNotesRestrictsFilePermissions(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "notes.jsonl")
	require.NoError(t, os.WriteFile(filename, []byte("stale contents"), 0644))
	require.NoError(t, os.Chmod(filename, 0644))

	backend := newBackend(t, testnetDisabled, regtestDisabled)
	defer backend.Close()
	backend.environment = fileExportEnvironment{filename: filename}
	require.NoError(t, backend.ExportNotes())

	info, err := os.Stat(filename)
	require.NoError(t, err)
	require.Equal(t, utilconfig.PrivateFileMode, info.Mode().Perm())
	contents, err := os.ReadFile(filename)
	require.NoError(t, err)
	require.Empty(t, contents)
}

// An existing log destination must be restricted before reading even a missing source log.
func TestExportLogsRestrictsFilePermissions(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "log.txt")
	require.NoError(t, os.WriteFile(filename, nil, 0644))
	require.NoError(t, os.Chmod(filename, 0644))

	backend := newBackend(t, testnetDisabled, regtestDisabled)
	defer backend.Close()
	backend.environment = fileExportEnvironment{filename: filename}
	require.Error(t, backend.ExportLogs())

	info, err := os.Stat(filename)
	require.NoError(t, err)
	require.Equal(t, utilconfig.PrivateFileMode, info.Mode().Perm())
}
