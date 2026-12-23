package baoctl

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPKISignRejectsInvalidInputBeforeLogin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "request.pem")
	const csr = "-----BEGIN CERTIFICATE REQUEST-----\nY3Ny\n-----END CERTIFICATE REQUEST-----\n"
	for _, tc := range []struct {
		name, input, want string
		args              []string
	}{
		{name: "private key", input: csr + "-----BEGIN PRIVATE KEY-----\na2V5\n-----END PRIVATE KEY-----\n", want: "只包含一份"},
		{name: "duplicate CSR", input: csr + csr, want: "只包含一份"},
		{name: "oversized CSR", input: strings.Repeat("x", maxCSRSize+1), want: "字节限制"},
		{name: "path traversal", input: csr, args: []string{"--mount", "test/../pki"}, want: "相对挂载路径"},
		{name: "query injection", input: csr, args: []string{"--auth-mount", "userpass?x=y"}, want: "相对挂载路径"},
		{name: "invalid role", input: csr, args: []string{"--role", "a/b"}, want: "签发角色"},
		{name: "password argument", input: csr, args: []string{"--password", "test-secret"}, want: "命令参数无效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.input), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"--state-dir", filepath.Join(dir, "absent"), "pki", "sign", "--address", "https://localhost", "--role", "signer", "--username", "operator", "--csr", path}
			err := Run(context.Background(), append(args, tc.args...), io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func TestPKISignResponseAndTokenCleanup(t *testing.T) {
	const cert = "-----BEGIN CERTIFICATE-----\nY2VydA==\n-----END CERTIFICATE-----\n"
	const issuer = "-----BEGIN CERTIFICATE-----\nY2E=\n-----END CERTIFICATE-----\n"
	const path = "pki/team/cel/sign/approved-server"
	for _, tc := range []struct {
		name, format, lease, tokenType string
		status, revokeStatus           int
		wantRevoke, wantErr            bool
		wantWarning                    string
	}{
		{name: "leaf", format: "pem", wantRevoke: true},
		{name: "chain", format: "json", wantRevoke: true},
		{name: "leased", format: "json", lease: "test-lease", wantWarning: "带租约"},
		{name: "batch", format: "pem", tokenType: "batch"},
		{name: "denied", format: "pem", status: 403, wantRevoke: true, wantErr: true},
		{name: "unknown outcome", format: "pem", status: 500, wantErr: true},
		{name: "cleanup failed", format: "pem", revokeStatus: 403, wantRevoke: true, wantWarning: "撤销失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := signRequest{CSR: "test-csr", TTL: "1h"}
			var revoked atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.Header.Get("X-Vault-Token") != "test-token" {
					t.Error("unexpected request method or credentials")
					w.WriteHeader(400)
					return
				}
				switch r.URL.Path {
				case "/v1/" + path:
					var got signRequest
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != request {
						t.Error("unexpected sign request")
					}
					if tc.status != 0 {
						http.Error(w, "test-secret", tc.status)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"lease_id": tc.lease, "data": map[string]any{
						"certificate": cert, "issuing_ca": issuer, "ca_chain": []string{issuer}, "serial_number": "aa:bb",
						"private_key": "test-secret",
					}})
				case "/v1/auth/token/revoke-self":
					revoked.Add(1)
					if tc.revokeStatus != 0 {
						http.Error(w, "test-secret", tc.revokeStatus)
						return
					}
					w.WriteHeader(204)
				default:
					t.Error("unexpected API path")
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			c := &Client{address: server.URL, http: server.Client()}
			var auth authResponse
			auth.Auth.Token, auth.Auth.Type = "test-token", tc.tokenType
			var out, stderr bytes.Buffer
			err := c.signCSR(context.Background(), auth, path, request, tc.format, &out, &stderr)
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected error %v", err)
			}
			if got := revoked.Load(); got > 1 || (got == 1) != tc.wantRevoke {
				t.Fatalf("unexpected number of revocations %d", got)
			}
			if (tc.wantWarning == "" && stderr.Len() != 0) || !strings.Contains(stderr.String(), tc.wantWarning) {
				t.Fatalf("unexpected stderr %q", stderr.String())
			}
			if strings.Contains(out.String()+stderr.String(), "test-secret") || (err != nil && strings.Contains(err.Error(), "test-secret")) {
				t.Fatal("server response leaked")
			}
			if tc.wantErr && out.Len() != 0 {
				t.Fatal("failed request produced certificate output")
			}
			if !tc.wantErr && tc.format == "pem" && out.String() != cert {
				t.Fatal("unexpected PEM output")
			}
			if !tc.wantErr && tc.format == "json" {
				var got signResponse
				if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.LeaseID != tc.lease || got.Data.Certificate != cert ||
					got.Data.SerialNumber != "aa:bb" || len(got.Data.Chain) != 1 || got.Data.Chain[0] != issuer || got.Data.IssuingCA != issuer {
					t.Fatal("unexpected JSON output")
				}
			}
		})
	}
}
