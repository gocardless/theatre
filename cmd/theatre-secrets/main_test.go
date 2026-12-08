package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/vault/api"
)

func TestRetry(t *testing.T) {
	transient := errors.New("context deadline exceeded")

	t.Run("succeeds once a transient failure clears", func(t *testing.T) {
		calls := 0
		err := retry(3, time.Millisecond, nil, func() error {
			calls++
			if calls < 3 {
				return transient
			}
			return nil
		})

		if err != nil {
			t.Fatalf("expected success, got %v", err)
		}
		if calls != 3 {
			t.Fatalf("expected 3 calls, got %d", calls)
		}
	})

	t.Run("returns the last error once attempts are exhausted", func(t *testing.T) {
		calls := 0
		err := retry(3, time.Millisecond, nil, func() error {
			calls++
			return transient
		})

		if !errors.Is(err, transient) {
			t.Fatalf("expected %v, got %v", transient, err)
		}
		if calls != 3 {
			t.Fatalf("expected 3 calls, got %d", calls)
		}
	})

	t.Run("does not retry after a success", func(t *testing.T) {
		calls := 0
		err := retry(3, time.Hour, nil, func() error {
			calls++
			return nil
		})

		if err != nil || calls != 1 {
			t.Fatalf("expected one successful call, got %d calls and %v", calls, err)
		}
	})

	t.Run("reports each retry with the attempt number and error", func(t *testing.T) {
		var retried []int
		_ = retry(3, time.Millisecond, func(attempt int, err error) {
			if !errors.Is(err, transient) {
				t.Fatalf("expected %v, got %v", transient, err)
			}
			retried = append(retried, attempt)
		}, func() error {
			return transient
		})

		if len(retried) != 2 || retried[0] != 1 || retried[1] != 2 {
			t.Fatalf("expected retries after attempts [1 2], got %v", retried)
		}
	})

	t.Run("treats fewer than one attempt as a single attempt", func(t *testing.T) {
		calls := 0
		_ = retry(0, time.Millisecond, nil, func() error {
			calls++
			return transient
		})

		if calls != 1 {
			t.Fatalf("expected 1 call, got %d", calls)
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
