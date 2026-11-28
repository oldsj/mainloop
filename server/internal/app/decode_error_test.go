package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oldsj/mainloop/server/internal/sessionfiles"
)

func TestRequestDecodeError(t *testing.T) {
	t.Parallel()
	handler := requestDecodeError(slog.New(slog.NewTextHandler(io.Discard, nil)))
	cases := []struct {
		name   string
		err    error
		status int
		detail string
	}{
		{"body over the cap, wrapped by the decoder", fmt.Errorf("decode: %w", &http.MaxBytesError{Limit: 1}), http.StatusRequestEntityTooLarge, "Request body too large"},
		{"malformed body", errors.New("invalid character 'x'"), http.StatusBadRequest, "Invalid request body"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/chat", nil), c.err)
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body is not {detail}: %q", rec.Body.String())
			}
			if rec.Code != c.status || body["detail"] != c.detail {
				t.Fatalf("got %d %q, want %d %q", rec.Code, body["detail"], c.status, c.detail)
			}
		})
	}
}

func TestBodyLimitIsLargerOnlyForAFileUpload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		method, path string
		want         int64
	}{
		{http.MethodPost, "/sessions/s1/files", sessionfiles.UploadBodyBytes},
		{http.MethodPost, "/sessions/s1/message", maxBodyBytes},
		{http.MethodPost, "/chat/images", maxBodyBytes},
		{http.MethodGet, "/sessions/s1/files", maxBodyBytes},
		{http.MethodPost, "/sessions/s1/files/f1", maxBodyBytes},
		{http.MethodPost, "/sessions//files", maxBodyBytes},
	}
	for _, c := range cases {
		got := bodyLimit(httptest.NewRequestWithContext(t.Context(), c.method, c.path, nil))
		if got != c.want {
			t.Errorf("%s %s: limit %d, want %d", c.method, c.path, got, c.want)
		}
	}
	// The largest allowed file, as base64 in a JSON body, fits the upload cap.
	if sessionfiles.UploadBodyBytes < sessionfiles.MaxBytes*4/3+1024 {
		t.Error("the upload cap is smaller than the largest file as base64")
	}
}
