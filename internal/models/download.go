package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Progress reports how an install is going.
type Progress struct {
	// Status is a short phrase: "resolving", "downloading", "linking",
	// "verifying", "installed", "up to date".
	Status string `json:"status,omitempty"`
	// File is the file being worked on, when there is one.
	File string `json:"file,omitempty"`
	// Completed and Total are bytes; Total is 0 when unknown.
	Completed int64 `json:"completed,omitempty"`
	Total     int64 `json:"total,omitempty"`
}

// stallTimeout is how long a download may go without receiving a byte
// before it is abandoned. It can be resumed: the partial file stays.
const stallTimeout = 60 * time.Second

// newHTTPClient builds the client installs download with. There is no overall
// timeout — a large model takes as long as it takes — but connecting, waiting
// for headers, and silences mid-body are each bounded.
func newHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			// A download must never be bounced from https to plain http,
			// where anyone on the path could swap the weights.
			if req.URL.Scheme != "https" && via[0].URL.Scheme == "https" {
				return fmt.Errorf("refusing redirect from https to %s", req.URL.Scheme)
			}
			return nil
		},
	}
}

// fetcher downloads files for one install.
type fetcher struct {
	client    *http.Client
	userAgent string
	// headers adds headers for a request, by host. It is how a Hugging Face
	// token reaches Hugging Face and nowhere else.
	headers func(u *url.URL) http.Header
	report  func(Progress)
}

func (f *fetcher) request(ctx context.Context, method, rawURL string, accept string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", f.userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if f.headers != nil {
		for k, vs := range f.headers(req.URL) {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
	}
	return req, nil
}

// getSmall fetches a small document — a manifest, a file listing — into
// memory, capped at limit bytes.
func (f *fetcher) getSmall(ctx context.Context, rawURL, accept string, limit int64) ([]byte, http.Header, error) {
	req, err := f.request(ctx, http.MethodGet, rawURL, accept)
	if err != nil {
		return nil, nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch %s: %w", redact(rawURL), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, statusError(rawURL, resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", redact(rawURL), err)
	}
	if int64(len(body)) > limit {
		return nil, nil, fmt.Errorf("%s is larger than expected", redact(rawURL))
	}
	return body, resp.Header, nil
}

// HTTPError is a download that the server refused.
type HTTPError struct {
	URL    string
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("%s returned %d %s", e.URL, e.Status, http.StatusText(e.Status))
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

func statusError(rawURL string, resp *http.Response) error {
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	text := strings.TrimSpace(string(snippet))
	if strings.HasPrefix(text, "<") {
		// An HTML error page says nothing a person can use here.
		text = ""
	}
	return &HTTPError{URL: redact(rawURL), Status: resp.StatusCode, Body: text}
}

// redact drops the query string, where signed CDN URLs carry their tokens.
func redact(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "the download URL"
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	return u.String()
}

// download fetches rawURL into dst, resuming from dst+".part" when an earlier
// attempt left one. size and sum (hex SHA-256) are checked when known; a file
// that fails either check is deleted, so a retry starts clean.
func (f *fetcher) download(ctx context.Context, rawURL, dst, label string, size int64, sum string) error {
	part := dst + ".part"
	out, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()

	have, err := out.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if size > 0 && have > size {
		if err := restart(out); err != nil {
			return err
		}
		have = 0
	}

	var h hash.Hash
	if sum != "" {
		h = sha256.New()
		if have > 0 {
			// Resuming: the bytes already on disk count toward the hash.
			if _, err := out.Seek(0, io.SeekStart); err != nil {
				return err
			}
			if _, err := io.CopyN(h, out, have); err != nil {
				return fmt.Errorf("re-read partial download: %w", err)
			}
		}
	}

	if size <= 0 || have < size {
		got, err := f.fetchInto(ctx, rawURL, out, have, label, size, h)
		if err != nil {
			return err
		}
		have = got
	}
	if size > 0 && have != size {
		os.Remove(part)
		return fmt.Errorf("%s: downloaded %d bytes, expected %d", label, have, size)
	}
	if h != nil {
		f.report(Progress{Status: "verifying", File: label, Completed: have, Total: have})
		if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, sum) {
			out.Close()
			os.Remove(part)
			return fmt.Errorf("%s: checksum mismatch (got sha256:%s, expected sha256:%s) — the download was corrupted or tampered with, and has been deleted", label, got, sum)
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(part, dst)
}

func restart(out *os.File) error {
	if err := out.Truncate(0); err != nil {
		return err
	}
	_, err := out.Seek(0, io.SeekStart)
	return err
}

// fetchInto streams rawURL into out from offset have, asking for a range when
// resuming. It returns the file's length afterwards.
func (f *fetcher) fetchInto(ctx context.Context, rawURL string, out *os.File, have int64, label string, size int64, h hash.Hash) (int64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	req, err := f.request(ctx, http.MethodGet, rawURL, "")
	if err != nil {
		return have, err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return have, fmt.Errorf("download %s: %w", label, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusPartialContent && have > 0:
		// Resuming as asked.
	case resp.StatusCode == http.StatusOK:
		// A server that ignores ranges sends the whole file again.
		if have > 0 {
			if err := restart(out); err != nil {
				return 0, err
			}
			if h != nil {
				h.Reset()
			}
			have = 0
		}
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		// The partial file is already complete, or the file changed under
		// it. Either way the checks after this decide; nothing to fetch.
		return have, nil
	default:
		return have, statusError(rawURL, resp)
	}

	total := size
	if total <= 0 && resp.ContentLength > 0 {
		total = have + resp.ContentLength
	}

	// A connection that goes quiet without closing would otherwise hang the
	// install forever; the watchdog turns silence into a resumable error.
	stalled := errors.New("the download stalled")
	watchdog := time.AfterFunc(stallTimeout, func() { cancel(stalled) })
	defer watchdog.Stop()

	var w io.Writer = out
	if h != nil {
		w = io.MultiWriter(out, h)
	}
	buf := make([]byte, 1<<20)
	last := time.Time{}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			watchdog.Reset(stallTimeout)
			if _, err := w.Write(buf[:n]); err != nil {
				return have, fmt.Errorf("write %s: %w", label, err)
			}
			have += int64(n)
			if now := time.Now(); now.Sub(last) >= 200*time.Millisecond {
				last = now
				f.report(Progress{Status: "downloading", File: label, Completed: have, Total: total})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if cause := context.Cause(ctx); errors.Is(cause, stalled) {
				return have, fmt.Errorf("%s: no data for %s — run the install again to resume", label, stallTimeout)
			}
			if ctx.Err() != nil {
				return have, ctx.Err()
			}
			return have, fmt.Errorf("download %s: %w — run the install again to resume", label, rerr)
		}
	}
	f.report(Progress{Status: "downloading", File: label, Completed: have, Total: total})
	return have, nil
}

// DownloadFile fetches rawURL into dst with the same guarantees an install
// gets: resumable from dst+".part", and checked against size and sum (hex
// SHA-256) when they are given.
func DownloadFile(ctx context.Context, rawURL, dst string, size int64, sum, userAgent string, progress func(Progress)) error {
	if progress == nil {
		progress = func(Progress) {}
	}
	f := &fetcher{client: newHTTPClient(), userAgent: userAgent, report: progress}
	return f.download(ctx, rawURL, dst, filepath.Base(dst), size, sum)
}
