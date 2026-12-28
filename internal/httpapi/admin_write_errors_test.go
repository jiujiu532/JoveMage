package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/config"
)

func TestWriteUpdateErrorsMapUnavailableAndRedactInternalSecrets(t *testing.T) {
	internalSecretErr := errors.New(`write failed at D:\secret\config.json with Authorization: Bearer sk-internal-secret`)
	cases := []struct {
		name     string
		err      error
		wantCode int
		wantType string
		write    func(*Server, *httptest.ResponseRecorder, *http.Request, error)
	}{
		{
			name:     "settings unavailable",
			err:      &config.ConfigUnavailableError{Err: internalSecretErr},
			wantCode: http.StatusServiceUnavailable,
			wantType: "settings_unavailable",
			write: func(s *Server, w *httptest.ResponseRecorder, r *http.Request, err error) {
				s.writeSettingsUpdateError(w, r, err)
			},
		},
		{
			name:     "proxy unavailable",
			err:      &config.ConfigUnavailableError{Err: internalSecretErr},
			wantCode: http.StatusServiceUnavailable,
			wantType: "proxy_unavailable",
			write: func(s *Server, w *httptest.ResponseRecorder, r *http.Request, err error) {
				s.writeProxyUpdateError(w, r, err)
			},
		},
		{
			name:     "account groups unavailable",
			err:      &accounts.UnavailableError{Err: internalSecretErr},
			wantCode: http.StatusServiceUnavailable,
			wantType: "accounts_unavailable",
			write: func(s *Server, w *httptest.ResponseRecorder, r *http.Request, err error) {
				s.writeAccountGroupsUpdateError(w, r, err)
			},
		},
		{
			name:     "settings generic 500 redacted",
			err:      internalSecretErr,
			wantCode: http.StatusInternalServerError,
			wantType: "settings_write_failed",
			write: func(s *Server, w *httptest.ResponseRecorder, r *http.Request, err error) {
				s.writeSettingsUpdateError(w, r, err)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/write", nil)
			tc.write(&Server{}, w, r, tc.err)
			if w.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantCode, w.Body.String())
			}
			var payload struct {
				Detail struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				} `json:"detail"`
			}
			if decodeErr := json.Unmarshal(w.Body.Bytes(), &payload); decodeErr != nil {
				t.Fatalf("decode response: %v; body=%s", decodeErr, w.Body.String())
			}
			if payload.Detail.Code != tc.wantType {
				t.Fatalf("code = %q, want %q; body=%s", payload.Detail.Code, tc.wantType, w.Body.String())
			}
			for _, secret := range []string{"sk-internal-secret", "config.json", `D:\secret`, "Authorization"} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("response leaked %q: %s", secret, w.Body.String())
				}
			}
		})
	}
}
