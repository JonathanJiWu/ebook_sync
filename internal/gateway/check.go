package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// OriginCheck is what CheckOrigin found.
type OriginCheck struct {
	At      string `json:"at"`
	URL     string `json:"url"`
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"` // what is wrong, for a person
}

// checkUA is the User-Agent of a Kobo Libra 2 on firmware 4.38, which some
// proxies may treat differently from a desktop browser's.
const checkUA = "Mozilla/5.0 (Linux; U; Android 2.0; en-us;) AppleWebKit/538.1 (KHTML, like Gecko) Version/4.0 Mobile Safari/538.1 (Kobo Touch 0388/4.38.21908)"

// CheckOrigin asks an online hub for CheckPath at its public origin, as a
// Kobo would ask (HTTP/1.1, accepting compressed replies, with a header as
// long as a sync token gets), over the internet and through the proxies in
// front of the hub. It checks that the reply arrives as the hub sent it: by
// a certificate the system trusts (for https), whole, with its
// Content-Length, neither chunked nor compressed, and with its long header.
// A nil transport uses one like the Kobo's: HTTP/1.1 only, no transparent
// decompression.
func CheckOrigin(ctx context.Context, origin string, tr http.RoundTripper) OriginCheck {
	u := strings.TrimSuffix(origin, "/") + CheckPath
	res := OriginCheck{At: model.FormatTime(time.Now()), URL: u}
	if tr == nil {
		var http1 http.Protocols
		http1.SetHTTP1(true)
		tr = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 20 * time.Second,
			Protocols:             &http1,
			DisableCompression:    true,
			DisableKeepAlives:     true,
		}
	}
	c := &http.Client{Transport: tr, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		res.Problem = fmt.Sprintf("%s is not an address ebook_sync can ask: %v", u, err)
		return res
	}
	req.Header.Set("User-Agent", checkUA)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	req.Header.Set(CheckPadHeader, strings.Repeat("k", CheckPadLen))
	resp, err := c.Do(req)
	if err != nil {
		res.Problem = describeCheckError(err)
		return res
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	want := CheckReply()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		res.Problem = fmt.Sprintf("The address redirects to %s. A Kobo does not follow redirects: set the public address to the one it redirects to.", resp.Header.Get("Location"))
	case resp.StatusCode == http.StatusRequestHeaderFieldsTooLarge || resp.StatusCode == http.StatusBadRequest && len(body) < 2048 && bytes.Contains(bytes.ToLower(body), []byte("header")):
		res.Problem = "A proxy in front of ebook_sync refused a request with a long header. A Kobo's sync requests carry headers that long; let the proxy accept larger headers."
	case resp.StatusCode != http.StatusOK:
		res.Problem = fmt.Sprintf("The address answered %s instead of ebook_sync's check reply. Check that it leads to this ebook_sync server.", resp.Status)
	case resp.ProtoMajor != 1 || resp.ProtoMinor != 1:
		res.Problem = fmt.Sprintf("The reply came over %s; a Kobo needs HTTP/1.1.", resp.Proto)
	case resp.Header.Get("Content-Encoding") != "":
		res.Problem = fmt.Sprintf("A proxy in front of ebook_sync compresses replies (%s), which can stop a Kobo's sync. Turn compression off for this address.", resp.Header.Get("Content-Encoding"))
	case len(resp.TransferEncoding) > 0:
		res.Problem = "A proxy in front of ebook_sync sends replies in chunks instead of with their length, which has been seen to stop a Kobo's sync. Have it pass replies on as they are (buffered, with their Content-Length)."
	case resp.ContentLength != int64(len(want)):
		res.Problem = fmt.Sprintf("A proxy in front of ebook_sync changed the length of a reply (%d bytes instead of %d).", resp.ContentLength, len(want))
	case rerr != nil:
		res.Problem = fmt.Sprintf("The reply was cut off: %v", rerr)
	case !bytes.Equal(body, want):
		res.Problem = "A proxy in front of ebook_sync changed the content of a reply. Check that the address leads to this ebook_sync server."
	case len(resp.Header.Get(CheckPadHeader)) != CheckPadLen:
		res.Problem = "A proxy in front of ebook_sync drops or cuts long reply headers. A Kobo's sync replies carry headers that long; let the proxy pass larger headers."
	default:
		res.OK = true
	}
	return res
}

// describeCheckError explains why the check request failed.
func describeCheckError(err error) string {
	var dns *net.DNSError
	var cert x509.UnknownAuthorityError
	var host x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	switch {
	case errors.As(err, &cert), errors.As(err, &host), errors.As(err, &invalid), errors.As(err, &verify):
		return fmt.Sprintf("Its certificate is not valid (%v). If you have just set up this address, its host may still be getting a certificate: check again in a few minutes.", err)
	case errors.As(err, &dns):
		return fmt.Sprintf("Its name could not be looked up (%v). Check the public address and its DNS record.", err)
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return fmt.Sprintf("It did not answer in time (%v).", err)
	}
	return fmt.Sprintf("It could not be reached (%v).", err)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}
