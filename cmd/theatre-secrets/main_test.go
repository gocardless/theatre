package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/hashicorp/vault/api"
)

// fakeVault answers the nth request with the nth handler, and counts the requests.
func fakeVault(t *testing.T, handlers ...http.HandlerFunc) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(atomic.AddInt32(&hits, 1))
		if n > len(handlers) {
			t.Errorf("unexpected request %d to %s", n, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		handlers[n-1](w, r)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

func TestVaultClientRetries(t *testing.T) {
	hang := func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }
	}
	secret := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"value":"s3cret"}}`)
	}

	options := func(address string, maxAttempts int) *vaultOptions {
		return &vaultOptions{Address: address, Timeout: 200 * time.Millisecond, MaxAttempts: maxAttempts}
	}

	read := func(t *testing.T, opts *vaultOptions) (*api.Secret, error) {
		t.Helper()
		client, err := opts.Client()
		if err != nil {
			t.Fatalf("failed to create client: %v", err)
		}
		return client.Logical().Read("secret/app")
	}

	t.Run("retries a read that times out, giving each attempt its own timeout", func(t *testing.T) {
		server, hits := fakeVault(t, hang, secret)

		resp, err := read(t, options(server.URL, 3))
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		if resp.Data["value"] != "s3cret" || atomic.LoadInt32(hits) != 2 {
			t.Fatalf("expected the secret after 2 requests, got %v after %d", resp.Data, *hits)
		}
	})

	t.Run("gives up after max attempts", func(t *testing.T) {
		server, hits := fakeVault(t, hang, hang)

		if _, err := read(t, options(server.URL, 2)); err == nil {
			t.Fatal("expected an error")
		}
		if atomic.LoadInt32(hits) != 2 {
			t.Fatalf("expected 2 requests, got %d", *hits)
		}
	})

	t.Run("does not retry a permission error", func(t *testing.T) {
		server, hits := fakeVault(t, status(http.StatusForbidden), secret)

		if _, err := read(t, options(server.URL, 3)); err == nil {
			t.Fatal("expected an error")
		}
		if atomic.LoadInt32(hits) != 1 {
			t.Fatalf("expected 1 request, got %d", *hits)
		}
	})

	t.Run("without max attempts one timeout covers the client's own retries", func(t *testing.T) {
		server, hits := fakeVault(t, hang, secret)

		if _, err := read(t, options(server.URL, 0)); err == nil {
			t.Fatal("expected the slow first attempt to fail the read")
		}
		if atomic.LoadInt32(hits) != 1 {
			t.Fatalf("expected 1 request, got %d", *hits)
		}
	})

	t.Run("retries the login, sending the token again", func(t *testing.T) {
		login := func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"jwt":"sa-token"`) {
				t.Errorf("expected the login body to be sent again, got %s", body)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"auth":{"client_token":"vault-token"}}`)
		}
		server, hits := fakeVault(t, status(http.StatusServiceUnavailable), login)

		opts := options(server.URL, 3)
		opts.AuthBackendMountPoint = "kubernetes"
		token, err := opts.Login("sa-token")
		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		if token != "vault-token" || atomic.LoadInt32(hits) != 2 {
			t.Fatalf("expected the token after 2 requests, got %q after %d", token, *hits)
		}
	})

	t.Run("logs each failed attempt", func(t *testing.T) {
		var lines []string
		previous := logger
		logger = funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{})
		t.Cleanup(func() { logger = previous })

		server, _ := fakeVault(t, status(http.StatusServiceUnavailable), secret)

		if _, err := read(t, options(server.URL, 3)); err != nil {
			t.Fatalf("expected success, got %v", err)
		}

		var failed []string
		for _, line := range lines {
			if strings.Contains(line, `"event"="vault_request.attempt_failed"`) {
				failed = append(failed, line)
			}
		}
		if len(failed) != 1 || !strings.Contains(failed[0], `"path"="/v1/secret/app"`) || !strings.Contains(failed[0], `"status"=503`) {
			t.Fatalf("expected one failed attempt with path and status, got %v", lines)
		}
	})
}

func TestLoadConfigFromFileVaultSettings(t *testing.T) {
	write := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("reads retry settings from the vault block", func(t *testing.T) {
		cfg, err := loadConfigFromFile(write(t, "environment:\n  FOO: bar\nvault:\n  max_attempts: 5\n  concurrency: 8\n"))
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if cfg.Vault.MaxAttempts != 5 || cfg.Vault.Concurrency != 8 {
			t.Fatalf("expected 5 attempts and 8 concurrent reads, got %+v", cfg.Vault)
		}
	})

	t.Run("leaves retry settings unset without a vault block", func(t *testing.T) {
		cfg, err := loadConfigFromFile(write(t, "environment:\n  FOO: bar\n"))
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if cfg.Vault != (vaultConfig{}) {
			t.Fatalf("expected empty vault settings, got %+v", cfg.Vault)
		}
	})
}

func TestVaultOptionsApplyConfig(t *testing.T) {
	t.Run("config file settings override the flags", func(t *testing.T) {
		opts := &vaultOptions{MaxAttempts: 2, Concurrency: 1}
		opts.applyConfig(vaultConfig{MaxAttempts: 5, Concurrency: 8})

		if opts.MaxAttempts != 5 || opts.Concurrency != 8 {
			t.Fatalf("expected 5 attempts and 8 concurrent reads, got %+v", opts)
		}
	})

	t.Run("unset config file settings keep the flag values", func(t *testing.T) {
		opts := &vaultOptions{MaxAttempts: 2, Concurrency: 1}
		opts.applyConfig(vaultConfig{})

		if opts.MaxAttempts != 2 || opts.Concurrency != 1 {
			t.Fatalf("expected flag values to be kept, got %+v", opts)
		}
	})
}

func TestFetchSecrets(t *testing.T) {
	keys := []string{"a", "b", "c", "d", "e", "f", "g", "h"}

	t.Run("returns the value of every key", func(t *testing.T) {
		values, err := fetchSecrets(keys, 3, func(key string) (string, error) {
			return "value-" + key, nil
		})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(values) != len(keys) {
			t.Fatalf("expected %d values, got %d", len(keys), len(values))
		}
		for _, key := range keys {
			if values[key] != "value-"+key {
				t.Fatalf("expected value-%s for %s, got %q", key, key, values[key])
			}
		}
	})

	t.Run("reads up to the concurrency limit at once", func(t *testing.T) {
		var inFlight, maxInFlight atomic.Int32
		_, err := fetchSecrets(keys, 3, func(key string) (string, error) {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				seen := maxInFlight.Load()
				if n <= seen || maxInFlight.CompareAndSwap(seen, n) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			return key, nil
		})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if maxInFlight.Load() != 3 {
			t.Fatalf("expected 3 reads in flight at most and at some point, got %d", maxInFlight.Load())
		}
	})

	t.Run("returns the first error and starts no further reads", func(t *testing.T) {
		failure := errors.New("context deadline exceeded")
		var calls atomic.Int32
		_, err := fetchSecrets(keys, 1, func(key string) (string, error) {
			calls.Add(1)
			return "", failure
		})
		if !errors.Is(err, failure) {
			t.Fatalf("expected %v, got %v", failure, err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 read, got %d", calls.Load())
		}
	})

	t.Run("treats a limit below one as one read at a time", func(t *testing.T) {
		var inFlight, maxInFlight atomic.Int32
		_, err := fetchSecrets(keys[:3], 0, func(key string) (string, error) {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			if n > maxInFlight.Load() {
				maxInFlight.Store(n)
			}
			time.Sleep(5 * time.Millisecond)
			return key, nil
		})
		if err != nil || maxInFlight.Load() != 1 {
			t.Fatalf("expected serial reads, got max %d in flight and %v", maxInFlight.Load(), err)
		}
	})
}

func TestExtractSecretValue(t *testing.T) {
	testCases := []struct {
		name          string
		resp          *api.Secret
		path          string
		expectedValue string
		expectedError string
	}{
		{
			name: "valid KV-v2 secret",
			resp: &api.Secret{
				Data: map[string]interface{}{
					"data": map[string]interface{}{
						"data": "super-secret-token",
					},
				},
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedValue: "super-secret-token",
		},
		{
			name:          "nil secret response",
			resp:          nil,
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "no secret data found at Vault KV path: secret/data/kubernetes/staging/app/token",
		},
		{
			name: "nil secret Data map",
			resp: &api.Secret{
				Data: nil,
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "no secret data found at Vault KV path: secret/data/kubernetes/staging/app/token",
		},
		{
			name: "KV-v1 response (missing outer data field)",
			resp: &api.Secret{
				Data: map[string]interface{}{
					"foo": "bar",
				},
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "unexpected response structure (KV v1 or non-KV engine?)",
		},
		{
			name: "KV-v2 deleted secret version (outer data is nil)",
			resp: &api.Secret{
				Data: map[string]interface{}{
					"data": nil,
				},
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "unexpected response structure (KV v1 or non-KV engine?)",
		},
		{
			name: "outer data is not a map",
			resp: &api.Secret{
				Data: map[string]interface{}{
					"data": "invalid-outer-type",
				},
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "unexpected response structure (KV v1 or non-KV engine?)",
		},
		{
			name: "missing inner data field (e.g. key named password)",
			resp: &api.Secret{
				Data: map[string]interface{}{
					"data": map[string]interface{}{
						"password": "secret-value",
					},
				},
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "missing inner 'data' field",
		},
		{
			name: "inner data is a map instead of a string",
			resp: &api.Secret{
				Data: map[string]interface{}{
					"data": map[string]interface{}{
						"data": map[string]interface{}{
							"nested": "val",
						},
					},
				},
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "data field is not a string (got map[string]interface {})",
		},
		{
			name: "inner data is an int instead of a string",
			resp: &api.Secret{
				Data: map[string]interface{}{
					"data": map[string]interface{}{
						"data": 12345,
					},
				},
			},
			path:          "secret/data/kubernetes/staging/app/token",
			expectedError: "data field is not a string (got int)",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			val, err := extractSecretValue(tc.resp, tc.path)

			if tc.expectedError != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, but got nil", tc.expectedError)
				}
				if !strings.Contains(err.Error(), tc.expectedError) {
					t.Fatalf("expected error containing %q, but got %q", tc.expectedError, err.Error())
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if val != tc.expectedValue {
					t.Fatalf("expected value %q, but got %q", tc.expectedValue, val)
				}
			}
		})
	}
}
