// Package kobosim simulates a Kobo on stock firmware talking to a sync
// endpoint, and the Kobo store behind it, for tests. The device keeps
// entitlements by Id the way Nickel does: a NewEntitlement or a
// ChangedEntitlement upserts, a new download URL clears the downloaded copy
// (the U2 update), and IsRemoved removes the book.
package kobosim

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// UserAgent is a Libra 2 style user agent.
const UserAgent = "Mozilla/5.0 (Linux; U; Android 2.0; en-us;) AppleWebKit/538.1 (KHTML, like Gecko) Version/4.0 Mobile Safari/538.1 (Kobo Touch 0388/4.38.21908)"

// Book is an entitlement as the device holds it.
type Book struct {
	ID           string
	Title        string
	Authors      []string
	Removed      bool
	URL          string
	Size         int64
	Format       string
	CoverImageID string
	File         []byte // the downloaded file; nil if not downloaded
	FileURL      string // where File came from
	FromStore    bool
	Envelope     json.RawMessage
	Announced    int // NewEntitlement count
	Changed      int // ChangedEntitlement count
}

// Device is a simulated Kobo.
type Device struct {
	Base      string // the api_endpoint: http://host:port/kobo/<token>
	Client    *http.Client
	KoboID    string // X-Kobo-DeviceId
	Auth      string // store bearer token
	UserAgent string
	Token     string // the last x-kobo-synctoken received
	Books     map[string]*Book
	Resources map[string]any
	Requests  int

	// Fault injection: the next DropAfter sync responses are lost after
	// the server sent them; the next DropBefore requests never arrive.
	DropAfter  int
	DropBefore int
}

// ErrLost is returned when fault injection drops a response.
var ErrLost = errors.New("kobosim: response lost")

// New creates a device for an endpoint.
func New(base string) *Device {
	return &Device{Base: strings.TrimSuffix(base, "/"), Client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}, KoboID: "N418000000001", Auth: "Bearer store-access-token", UserAgent: UserAgent, Books: map[string]*Book{}}
}

func (d *Device) newRequest(method, url string, body []byte) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", d.UserAgent)
	req.Header.Set("Accept", "application/json")
	if d.Auth != "" {
		req.Header.Set("Authorization", d.Auth)
	}
	if d.KoboID != "" {
		req.Header.Set("X-Kobo-DeviceId", d.KoboID)
	}
	req.Header.Set("X-Kobo-AppVersion", "4.38.21908")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// Do sends a request to a path under the endpoint and reads the response.
func (d *Device) Do(method, path string, body []byte, hdr map[string]string) (*http.Response, []byte, error) {
	url := path
	if !strings.HasPrefix(path, "http") {
		url = d.Base + path
	}
	req, err := d.newRequest(method, url, body)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	d.Requests++
	resp, err := d.Client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.ContentLength < 0 && !resp.Uncompressed && method != http.MethodHead {
		// Nickel has been seen to fail on chunked replies, so the simulated
		// device refuses any reply that does not say its length.
		err = fmt.Errorf("kobosim: %s %s: the reply has no Content-Length", method, path)
	}
	return resp, b, err
}

// Init fetches the Resources, as Nickel does at the start of a sync.
func (d *Device) Init() error {
	resp, body, err := d.Do(http.MethodGet, "/v1/initialization", nil, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("initialization: %s", resp.Status)
	}
	var v struct {
		Resources map[string]any
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return err
	}
	if resp.Header.Get("X-Kobo-Apitoken") != "e30=" {
		return errors.New("initialization: missing x-kobo-apitoken")
	}
	d.Resources = v.Resources
	return nil
}

// Sync is one tap on Sync: pages until the server stops saying "continue".
// It returns the number of pages fetched.
func (d *Device) Sync() (int, error) {
	if err := d.Init(); err != nil {
		return 0, err
	}
	for page := 1; page <= 100; page++ {
		more, err := d.SyncPage()
		if err != nil {
			return page, err
		}
		if !more {
			return page, nil
		}
	}
	return 100, errors.New("sync: more than 100 pages")
}

// SyncPage fetches and applies one sync page.
func (d *Device) SyncPage() (bool, error) {
	if d.DropBefore > 0 {
		d.DropBefore--
		return false, ErrLost
	}
	hdr := map[string]string{}
	if d.Token != "" {
		hdr["X-Kobo-SyncToken"] = d.Token
	}
	resp, body, err := d.Do(http.MethodGet, "/v1/library/sync", nil, hdr)
	if err != nil {
		return false, err
	}
	if d.DropAfter > 0 {
		d.DropAfter--
		return false, ErrLost
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("sync: %s: %s", resp.Status, body)
	}
	var envs []map[string]json.RawMessage
	if err := json.Unmarshal(body, &envs); err != nil {
		return false, fmt.Errorf("sync: %w", err)
	}
	for _, e := range envs {
		if err := d.apply(e); err != nil {
			return false, err
		}
	}
	if t := resp.Header.Get("X-Kobo-SyncToken"); t != "" {
		d.Token = t
	}
	return resp.Header.Get("X-Kobo-Sync") == "continue", nil
}

type entitlement struct {
	BookEntitlement struct {
		ID        string `json:"Id"`
		IsRemoved bool   `json:"IsRemoved"`
	} `json:"BookEntitlement"`
	BookMetadata struct {
		Title        string   `json:"Title"`
		Contributors []string `json:"Contributors"`
		CoverImageID string   `json:"CoverImageId"`
		DownloadUrls []struct {
			Format string `json:"Format"`
			Size   int64  `json:"Size"`
			URL    string `json:"Url"`
		} `json:"DownloadUrls"`
	} `json:"BookMetadata"`
}

func (d *Device) apply(env map[string]json.RawMessage) error {
	raw, isNew := env["NewEntitlement"]
	if !isNew {
		var ok bool
		if raw, ok = env["ChangedEntitlement"]; !ok {
			return nil // tags, reading states and other kinds are not simulated
		}
	}
	var e entitlement
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	id := e.BookEntitlement.ID
	if id == "" {
		return errors.New("entitlement without Id")
	}
	b := d.Books[id]
	if b == nil {
		b = &Book{ID: id}
		d.Books[id] = b
	}
	b.Envelope = raw
	if isNew {
		b.Announced++
	} else {
		b.Changed++
	}
	if e.BookEntitlement.IsRemoved {
		b.Removed, b.File, b.FileURL = true, nil, ""
		return nil
	}
	b.Removed = false
	b.Title, b.Authors, b.CoverImageID = e.BookMetadata.Title, e.BookMetadata.Contributors, e.BookMetadata.CoverImageID
	if len(e.BookMetadata.DownloadUrls) > 0 {
		u := e.BookMetadata.DownloadUrls[0]
		b.URL, b.Size, b.Format = u.URL, u.Size, u.Format
	}
	if b.FileURL != "" && b.FileURL != b.URL {
		b.File, b.FileURL = nil, "" // U2: a new URL means the copy is stale
	}
	return nil
}

// Visible lists the books in My Books.
func (d *Device) Visible() map[string]*Book {
	out := map[string]*Book{}
	for id, b := range d.Books {
		if !b.Removed {
			out[id] = b
		}
	}
	return out
}

// Download fetches a book the user tapped and checks it the way the
// device would: the Content-Length and the size must match the entitlement.
func (d *Device) Download(id string) error {
	b := d.Books[id]
	if b == nil || b.Removed {
		return fmt.Errorf("download: no book %s", id)
	}
	resp, body, err := d.Do(http.MethodGet, b.URL, nil, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: %s", resp.Status)
	}
	if resp.ContentLength != b.Size {
		return fmt.Errorf("download: Content-Length %d, entitlement says %d", resp.ContentLength, b.Size)
	}
	return d.finish(b, resp, body)
}

// Refresh takes the address of a book's file from the book's details. A Libra
// Colour was seen to ask for them before each download.
func (d *Device) Refresh(id string) error {
	_, body, err := d.Do(http.MethodGet, "/v1/library/"+id+"/metadata", nil, nil)
	if err != nil {
		return err
	}
	var details []struct {
		DownloadUrls []struct {
			Size int64  `json:"Size"`
			URL  string `json:"Url"`
		} `json:"DownloadUrls"`
	}
	if err := json.Unmarshal(body, &details); err != nil || len(details) == 0 || len(details[0].DownloadUrls) == 0 {
		return fmt.Errorf("details: no address in %s", body)
	}
	b := d.Books[id]
	b.URL, b.Size = details[0].DownloadUrls[0].URL, details[0].DownloadUrls[0].Size
	return nil
}

func (d *Device) finish(b *Book, resp *http.Response, body []byte) error {
	if int64(len(body)) != b.Size {
		return fmt.Errorf("download: %d bytes, entitlement says %d", len(body), b.Size)
	}
	if et := resp.Header.Get("ETag"); et != "" {
		sum := sha256.Sum256(body)
		if et != `"sha256:`+hex.EncodeToString(sum[:])+`"` {
			return fmt.Errorf("download: ETag %s does not match the bytes", et)
		}
	}
	b.File, b.FileURL = body, b.URL
	return nil
}

// DownloadResume fetches a book with a Range request from offset, and
// completes the file with prefix (the bytes already received).
func (d *Device) DownloadResume(id string, prefix []byte) error {
	b := d.Books[id]
	if b == nil {
		return fmt.Errorf("download: no book %s", id)
	}
	resp, body, err := d.Do(http.MethodGet, b.URL, nil, map[string]string{"Range": fmt.Sprintf("bytes=%d-", len(prefix))})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("resume: %s", resp.Status)
	}
	return d.finish(b, resp, append(append([]byte{}, prefix...), body...))
}

// PutState reports a reading state, as Nickel does when a book is closed or
// the device sleeps.
func (d *Device) PutState(id, status, source string, percent float64) error {
	ts := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	st := map[string]any{
		"EntitlementId": id, "LastModified": ts, "PriorityTimestamp": ts,
		"StatusInfo": map[string]any{"LastModified": ts, "Status": status},
		"CurrentBookmark": map[string]any{"LastModified": ts, "ProgressPercent": percent,
			"Location": map[string]any{"Value": "kobo.3.1", "Type": "KoboSpan", "Source": source}},
	}
	body, _ := json.Marshal(map[string]any{"ReadingStates": []any{st}})
	resp, rb, err := d.Do(http.MethodPut, "/v1/library/"+id+"/state", body, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || !bytes.Contains(rb, []byte(`"RequestResult":"Success"`)) {
		return fmt.Errorf("state: %s %s", resp.Status, rb)
	}
	return nil
}

// Delete is "Remove from My Books" on the device.
func (d *Device) Delete(id string) error {
	resp, _, err := d.Do(http.MethodDelete, "/v1/library/"+id, nil, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("delete: %s", resp.Status)
	}
	if b := d.Books[id]; b != nil {
		b.Removed, b.File, b.FileURL = true, nil, ""
	}
	return nil
}

// CoverURL fills the device's cover template for an image.
func (d *Device) CoverURL(imageID string, w, h int) string {
	t, _ := d.Resources["image_url_quality_template"].(string)
	return strings.NewReplacer("{ImageId}", imageID, "{Width}", fmt.Sprint(w), "{Height}", fmt.Sprint(h),
		"{Quality}", "100", "{IsGreyscale}", "true").Replace(t)
}

// Reset is a factory reset or sign-out: the device forgets everything.
func (d *Device) Reset() {
	d.Token = ""
	d.Books = map[string]*Book{}
}
