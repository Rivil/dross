package notify

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// Push and Desktop send one notification from the laptop. Each tries once and
// has no error to return: a notification that did not go out is a Result, and
// never a reason to stop what the caller is doing.

// SendLimit is the longest that Push or Desktop takes.
const SendLimit = 10 * time.Second

// sendLimit is a var so a test need not wait that long.
var sendLimit = SendLimit

// Result is how one send went. The zero value is not delivered.
type Result struct {
	Delivered bool
	// Reason is why it was not delivered. It is one of the texts in this
	// package, with at most a status or exit code filled in: what a server or a
	// program said can hold the token or the topic, and goes no further.
	Reason string
}

func failed(reason string) Result { return Result{Reason: reason} }

const reasonTimedOut = "timed out"

// Push posts body to n's topic. n has passed Config.Validate, as everything
// that Load returns has.
//
// A push that timed out, or whose connection was lost, may still have arrived.
func Push(n Ntfy, title, body string) Result {
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(n.Server, "/")+"/"+n.Topic, strings.NewReader(body))
	if err != nil {
		return failed("the server's address cannot be used")
	}
	req.Header.Set("Title", title)
	if n.Token != "" {
		req.Header.Set("Authorization", "Bearer "+string(n.Token))
	}
	client := http.Client{
		Timeout: sendLimit,
		// Followed, a redirect would take the notification to a server that
		// nobody configured.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return failed(connectionReason(err))
	}
	_ = resp.Body.Close() // never read; the status is the whole answer
	if resp.StatusCode/100 == 2 {
		return Result{Delivered: true}
	}
	return failed(HTTPReason(resp.StatusCode))
}

// HTTPReason says why a push failed that the server answered with code, which is
// not a 2xx.
func HTTPReason(code int) string {
	why := "the server did not accept the push"
	switch {
	case code/100 == 3:
		why = "the server redirects to another address, and a push does not follow"
	case code == http.StatusUnauthorized:
		why = "the server did not accept the token, or wants one"
	case code == http.StatusForbidden:
		why = "the server does not allow sending to this topic"
	case code == http.StatusNotFound:
		why = "there is no ntfy topic at this address"
	case code == http.StatusTooManyRequests:
		why = "the server has had too many pushes from here"
	case code/100 == 5:
		why = "the server has a problem of its own"
	}
	return fmt.Sprintf("%s (HTTP %d)", why, code)
}

// connectionReason says why there was no answer. err itself names the URL, and
// with it the topic.
func connectionReason(err error) string {
	var timeout net.Error
	var dns *net.DNSError
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return reasonTimedOut
	case errors.As(err, &dns) && dns.IsNotFound:
		return "the server's name was not found"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the server refused the connection"
	default:
		return "the connection failed before the server answered"
	}
}
