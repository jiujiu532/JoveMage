package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
)

func TestWriteUpdateErrorsMapStaleConfigToConflict(t *testing.T) {
	cases := []struct {
		name  string
		write func(*Server, *httptest.ResponseRecorder, *http.Request, error)
		want  string
	}{
		{
			name: "settings",
			write: func(s *Server, w *httptest.ResponseRecorder, r *http.Request, err error) {
				s.writeSettingsUpdateError(w, r, err)
			},
			want: "Settings 写入被拒绝",
		},
		{
			name: "proxy",
			write: func(s *Server, w *httptest.ResponseRecorder, r *http.Request, err error) {
				s.writeProxyUpdateError(w, r, err)
			},
			want: "Proxy 写入被拒绝",
		},
		{
			name: "account groups",
			write: func(s *Server, w *httptest.ResponseRecorder, r *http.Request, err error) {
				s.writeAccountGroupsUpdateError(w, r, err)
			},
			want: "Account Groups 写入被拒绝",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/write", nil)
			err := &config.StaleConfigError{
				CurrentChecksum:  "current-checksum-secret",
				BaselineChecksum: "baseline-checksum-secret",
			}
			tc.write(&Server{}, w, r, err)
			if w.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body=%s", w.Code, w.Body.String())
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
			if payload.Detail.Code != "stale_config" {
				t.Fatalf("code = %q, want stale_config; body=%s", payload.Detail.Code, w.Body.String())
			}
			if !strings.Contains(payload.Detail.Error, tc.want) {
				t.Fatalf("error = %q, want %q", payload.Detail.Error, tc.want)
			}
			for _, secret := range []string{"current-checksum-secret", "baseline-checksum-secret", "config.json"} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("response leaked %q: %s", secret, w.Body.String())
				}
			}
		})
	}
}
