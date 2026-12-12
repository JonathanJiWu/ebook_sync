package gateway

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
)

func TestDescribeCheckError(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{Err: "no such host", Name: "books.example.com", IsNotFound: true}, "could not be looked up"},
		{fmt.Errorf("get: %w", context.DeadlineExceeded), "did not answer in time"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "i/o timeout", IsTimeout: true}}, "could not be looked up"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}}, "did not answer in time"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("connection refused")}, "could not be reached"},
	} {
		if got := describeCheckError(c.err); !strings.Contains(got, c.want) {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }
