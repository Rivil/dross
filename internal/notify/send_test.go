package notify

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// limitSends shortens the limit of a send for one test.
func limitSends(t *testing.T, d time.Duration) {
	t.Helper()
	old := sendLimit
	t.Cleanup(func() { sendLimit = old })
	sendLimit = d
}

func TestPushPostsOnceToTheTopic(t *testing.T) {
	const title, body = "shop: cart finished on helicon", "first line\nsecond \"line\" ünï"
	cases := []struct {
		name, slash string
		token       Token
		auth        []string
	}{
		{"no token", "", "", nil},
		{"token", "", canary, []string{"Bearer " + canary}},
		{"server with a slash", "/", "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				got, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if r.Method != http.MethodPost || r.URL.String() != "/my-topic" || string(got) != body {
					t.Errorf("got %s %s with body %q", r.Method, r.URL, got)
				}
				if r.Header.Get("Title") != title {
					t.Errorf("Title = %q, want %q", r.Header.Get("Title"), title)
				}
				if auth := r.Header.Values("Authorization"); strings.Join(auth, "|") != strings.Join(c.auth, "|") {
					t.Errorf("Authorization = %q, want %q", auth, c.auth)
				}
			}))
			t.Cleanup(srv.Close)
			got := Push(Ntfy{Server: srv.URL + c.slash, Topic: "my-topic", Token: c.token}, title, body)
			if got != (Result{Delivered: true}) {
				t.Errorf("Push = %+v, want delivered", got)
			}
			if n := requests.Load(); n != 1 {
				t.Errorf("the server saw %d requests, want 1", n)
			}
		})
	}
}

func TestPushTimesOutOnce(t *testing.T) {
	limitSends(t, 200*time.Millisecond)
	var requests atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		<-release
	}))
	t.Cleanup(func() { close(release); srv.Close() })

	done := make(chan Result, 1)
	go func() { done <- Push(Ntfy{Server: srv.URL, Topic: "my-topic"}, "title", "body") }()
	select {
	case got := <-done:
		if got != (Result{Reason: "timed out"}) {
			t.Errorf("Push = %+v, want failed: timed out", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Push is still waiting long after its limit")
	}
	// A second try would have been made before Push returned, but its request
	// may take a moment to reach the handler.
	time.Sleep(100 * time.Millisecond)
	if n := requests.Load(); n != 1 {
		t.Errorf("the server saw %d requests, want 1", n)
	}
}

func TestSendLimitIsTenSeconds(t *testing.T) {
	if sendLimit != 10*time.Second {
		t.Errorf("a send may take %v, want 10s", sendLimit)
	}
}

func TestPushDoesNotFollowRedirects(t *testing.T) {
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		var second atomic.Int32
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { second.Add(1) }))
		t.Cleanup(other.Close)
		srv := httptest.NewServer(http.RedirectHandler(other.URL+"/my-topic", code))
		t.Cleanup(srv.Close)

		got := Push(Ntfy{Server: srv.URL, Topic: "my-topic", Token: canary}, "title", "body")
		if got != (Result{Reason: HTTPReason(code)}) || !strings.Contains(got.Reason, "redirect") {
			t.Errorf("Push = %+v, want failed because of the redirect (%d)", got, code)
		}
		if n := second.Load(); n != 0 {
			t.Errorf("HTTP %d: the second server saw %d requests, want none", code, n)
		}
	}
}

func TestHTTPReasonTellsTheServersFaultFromARefusal(t *testing.T) {
	for code, want := range map[int]string{
		500: "the server has a problem of its own (HTTP 500)",
		503: "the server has a problem of its own (HTTP 503)",
		418: "the server did not accept the push (HTTP 418)",
	} {
		if got := HTTPReason(code); got != want {
			t.Errorf("HTTPReason(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestPushFailuresHaveTheirOwnReasons(t *testing.T) {
	const topic = "CANARY-topic"
	// answer is a server that repeats the request's secrets with this code.
	answer := func(code int) func(*testing.T) string {
		return func(t *testing.T) string {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Echo", r.Header.Get("Authorization"))
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "CANARY-body "+r.URL.Path+" "+r.Header.Get("Authorization"))
			}))
			t.Cleanup(srv.Close)
			return srv.URL
		}
	}
	cases := []struct {
		name, want string
		server     func(*testing.T) string
	}{
		{"401", "HTTP 401", answer(401)},
		{"403", "HTTP 403", answer(403)},
		{"404", "HTTP 404", answer(404)},
		{"418", "HTTP 418", answer(418)},
		{"429", "HTTP 429", answer(429)},
		{"500", "HTTP 500", answer(500)},
		{"refused connection", "refused the connection", func(*testing.T) string {
			srv := httptest.NewServer(http.NotFoundHandler())
			srv.Close()
			return srv.URL
		}},
		// Not looked up for real: some resolvers have an address for every name.
		{"unknown host", "name was not found", func(t *testing.T) string {
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			http.DefaultTransport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "CANARY.invalid", IsNotFound: true}}
			}}
			return "http://CANARY.invalid"
		}},
		{"lost connection", "before the server answered", func(t *testing.T) string {
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
			t.Cleanup(srv.Close)
			return srv.URL
		}},
		{"unusable address", "cannot be used", func(*testing.T) string { return "http://CANARY\x7f" }},
	}
	seen := map[string]string{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Push(Ntfy{Server: c.server(t), Topic: topic, Token: canary}, "CANARY-title", "CANARY-text")
			if got.Delivered || !strings.Contains(got.Reason, c.want) {
				t.Errorf("Push = %+v, want failed with %q", got, c.want)
			}
			if strings.Contains(got.Reason, "CANARY") {
				t.Errorf("the reason repeats the request or the answer: %q", got.Reason)
			}
			text, _, _ := strings.Cut(got.Reason, " (HTTP")
			if other, dup := seen[text]; dup {
				t.Errorf("the reason %q is also the one for %s", text, other)
			}
			seen[text] = c.name
		})
	}
}
