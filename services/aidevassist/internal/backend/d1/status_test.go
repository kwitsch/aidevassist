package d1

import (
	"context"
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
	"unicode/utf8"
)

// refusing answers every request with code and body and counts them.
func refusing(t *testing.T, code int, body string, calls *atomic.Int32) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)

		// A long request is read to its end, or the client may see a reset in place of the status.
		_, _ = io.Copy(io.Discard, r.Body)

		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	return srv
}

var yesNo = map[string]Question{"q0": {Type: "noul", Instructions: "yes?"}}

// A refusal of one request says nothing about the endpoint: the next caller is not locked out.
func TestRefusedRequestOpensNoCooldown(t *testing.T) {
	cases := []struct {
		code int
		cool bool
	}{
		{http.StatusBadRequest, false},
		{http.StatusRequestEntityTooLarge, false},
		{http.StatusUnprocessableEntity, false},
		{http.StatusUnauthorized, true},
		{http.StatusNotFound, true},
		{http.StatusTooManyRequests, true},
		{http.StatusInternalServerError, true},
	}

	for _, tc := range cases {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			var calls atomic.Int32

			c := &Client{URL: refusing(t, tc.code, "", &calls).URL, Timeout: time.Second, Cooldown: time.Minute}

			for range 2 {
				if _, _, err := c.Ask(context.Background(), "s", yesNo); err == nil {
					t.Fatal("want an error")
				}
			}

			want := int32(2)
			if tc.cool {
				want = 1
			}

			if calls.Load() != want {
				t.Errorf("%d requests, want %d", calls.Load(), want)
			}

			if st := c.Stats(); st.Failures != int64(want) {
				t.Errorf("stats = %+v, want every refusal counted as a failure", st)
			}
		})
	}
}

func TestStatusErrorCarriesTheEndpointsReason(t *testing.T) {
	var calls atomic.Int32

	srv := refusing(t, http.StatusBadRequest, `{"error":{"code":400,"message":"model 'nope' not found (key tok-123)"}}`, &calls)

	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("tok-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c := &Client{URL: srv.URL, Timeout: time.Second, TokenFile: file}

	_, _, err := c.Ask(context.Background(), "s", yesNo)
	if err == nil || err.Error() != "decision model: status 400: model 'nope' not found (key <token>)" {
		t.Fatalf("err = %v, want the endpoint's reason without the token", err)
	}

	var se *StatusError
	if !errors.As(err, &se) || se.Status() != "decision model: status 400" {
		t.Errorf("Status() must leave the endpoint's text out, got %+v", se)
	}
}

func TestStatusReasonIsCutOnARuneBoundary(t *testing.T) {
	var calls atomic.Int32

	srv := refusing(t, http.StatusBadRequest, `{"error":{"message":"`+strings.Repeat("a", 199)+`ü tail"}}`, &calls)

	_, _, err := (&Client{URL: srv.URL, Timeout: time.Second}).Ask(context.Background(), "s", yesNo)
	if err == nil || !utf8.ValidString(err.Error()) || strings.Contains(err.Error(), "tail") {
		t.Errorf("err = %v, want at most 200 bytes of valid UTF-8", err)
	}
}

func TestBaseURLMayEndInV1(t *testing.T) {
	for _, suffix := range []string{"", "/", "/v1", "/v1/", "/proxy/v1"} {
		t.Run(suffix, func(t *testing.T) {
			var path string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				_, _ = w.Write([]byte(`{"model":"m","answers":{"q0":{"type":"noul","noul":0.5}}}`))
			}))
			defer srv.Close()

			if _, _, err := (&Client{URL: srv.URL + suffix, Timeout: time.Second}).Ask(context.Background(), "s", yesNo); err != nil {
				t.Fatal(err)
			}

			want := "/v1/systemone"
			if strings.HasPrefix(suffix, "/proxy") {
				want = "/proxy/v1/systemone"
			}

			if path != want {
				t.Errorf("path = %q, want %q", path, want)
			}
		})
	}
}

// A redirect could carry the request to another machine than the egress check looked at.
func TestRedirectIsNotFollowed(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var calls atomic.Int32

			other := refusing(t, http.StatusOK, "", &calls)
			srv := httptest.NewServer(http.RedirectHandler(other.URL, code))
			t.Cleanup(srv.Close)

			c := &Client{URL: srv.URL, Timeout: time.Second}
			_, _, err := c.Ask(context.Background(), "s", yesNo)

			var se *StatusError
			if !errors.As(err, &se) || se.Code != code {
				t.Errorf("err = %v, want status %d", err, code)
			}

			if n := calls.Load(); n != 0 {
				t.Errorf("redirect target got %d requests, want none", n)
			}
		})
	}
}

func TestCooldownDefaultsTo15Seconds(t *testing.T) {
	if got := (&Client{}).cooldown(); got != 15*time.Second {
		t.Errorf("cooldown of the zero value = %v, want 15 s", got)
	}

	if got := (&Client{Cooldown: time.Minute}).cooldown(); got != time.Minute {
		t.Errorf("cooldown = %v, want the configured minute", got)
	}
}
