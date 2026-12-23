// SPDX-License-Identifier: Apache-2.0

package electrum

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/coins/btc/blockchain"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/test"
	"github.com/BitBoxSwiss/block-client-go/electrum"
	"github.com/BitBoxSwiss/block-client-go/jsonrpc/types"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDownloadCert(t *testing.T) {
	tt := []struct{ targetServer, wantServerName string }{
		{"node.example.org:123", "node.example.org"},
		{"1.2.3.4:123", ""},
	}
	for _, testcase := range tt {
		t.Run(testcase.targetServer, func(t *testing.T) {
			// Set up a fake ElectrumX node.
			var didHandshake bool
			fakeNode := &test.TCPServer{
				GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
					didHandshake = true
					assert.Equal(t, testcase.wantServerName, hello.ServerName, "hello.ServerName")
					return test.TCPServerCert, nil
				},
			}
			fakeNode.StartTLS(func(conn net.Conn) {
				conn.Write([]byte("ok")) // unused; just to finish TLS handshake
				conn.Close()
			})
			defer fakeNode.Close()

			// Make sure the client always connects directly to the fake node.
			dialer := &test.Dialer{DialFn: func(network, addr string) (net.Conn, error) {
				assert.Equal(t, testcase.targetServer, addr, "dialer addr")
				return fakeNode.Dialer().Dial(network, addr)
			}}

			// Run the test.
			done := make(chan struct{})
			go func() {
				cert, err := DownloadCert(testcase.targetServer, dialer)
				require.NoError(t, err, "DownloadCert")
				expected, actual := strings.TrimSpace(test.TCPServerCertPub), strings.TrimSpace(cert)
				assert.Equal(t, expected, actual, "DownloadCert")
				assert.True(t, didHandshake, "didHandshake")
				close(done)
			}()

			select {
			case <-time.After(3 * time.Second):
				t.Fatal("DownloadCert took too long to return")
			case <-done:
				// ok
			}
		})
	}
}

func TestEstablishConnectionTLS(t *testing.T) {
	tt := []struct{ targetServer, wantServerName string }{
		{"node.example.org:123", "node.example.org"},
		{"1.2.3.4:123", ""},
	}
	for _, testcase := range tt {
		t.Run(testcase.targetServer, func(t *testing.T) {
			// Set up a fake ElectrumX node.
			var didHandshake bool
			fakeNode := &test.TCPServer{
				GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
					didHandshake = true
					assert.Equal(t, testcase.wantServerName, hello.ServerName, "hello.ServerName")
					return test.TCPServerCert, nil
				},
			}
			fakeNode.StartTLS(func(conn net.Conn) {
				io.Copy(conn, conn) // echo back all incoming data
				conn.Close()
			})
			defer fakeNode.Close()

			// Make sure the client always connects directly to the fake node.
			dialer := &test.Dialer{DialFn: func(network, addr string) (net.Conn, error) {
				assert.Equal(t, testcase.targetServer, addr, "dialer addr")
				return fakeNode.Dialer().Dial(network, addr)
			}}

			// Run the test.
			info := &config.ServerInfo{
				Server:  testcase.targetServer,
				TLS:     true,
				PEMCert: test.TCPServerCertPub,
			}
			done := make(chan struct{})
			go func() {
				conn, err := establishConnection(info, dialer)
				require.NoError(t, err, "establishConnection")
				conn.Write([]byte("hello"))
				var buf = make([]byte, 5)
				conn.Read(buf)
				assert.Equal(t, "hello", string(buf), "conn.Read")
				conn.Close()
				assert.True(t, didHandshake, "didHandshake")
				close(done)
			}()

			select {
			case <-time.After(3 * time.Second):
				t.Fatal("establishConnection took too long to return")
			case <-done:
				// ok
			}
		})
	}
}

// A wrong-height proof is invalid, while a server error with identical wording supplies
// no evidence. The decision must come from an actual JSON-RPC result.
func TestMerkleHeightMismatch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   map[string]any
		invalid bool
	}{
		{"wrong height", map[string]any{"result": map[string]any{"block_height": 12, "merkle": []string{}, "pos": 0}}, true},
		{"RPC error", map[string]any{"error": map[string]string{"message": "height should be 10, but got 12"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := &electrum.Options{SoftwareVersion: "wallet-test", MethodTimeout: time.Second, PingInterval: -1,
				Dial: func() (net.Conn, error) {
					clientConn, serverConn := net.Pipe()
					go func() {
						defer serverConn.Close()
						decoder, encoder := json.NewDecoder(serverConn), json.NewEncoder(serverConn)
						for {
							var req types.Request
							if decoder.Decode(&req) != nil {
								return
							}
							reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
							switch req.Method {
							case "server.version":
								reply["result"] = []string{"fixture", "1.4"}
							case "blockchain.transaction.get_merkle":
								for k, v := range tc.reply {
									reply[k] = v
								}
							default:
								return
							}
							if encoder.Encode(reply) != nil {
								return
							}
						}
					}()
					return clientConn, nil
				}}
			peer, err := electrum.Connect(opts)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			c := &client{client: peer, opts: opts, ctx: ctx, cancel: cancel}
			defer c.Close()
			_, err = c.GetMerkle(chainhash.Hash{}, 10)
			require.Error(t, err)
			if tc.invalid {
				require.ErrorIs(t, err, blockchain.ErrInvalidMerkleProof)
			} else {
				require.NotErrorIs(t, err, blockchain.ErrInvalidMerkleProof)
			}
		})
	}
}
