package keypool

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSendScrubsExactAPIKeyFromProviderErrorBody(t *testing.T) {
	// Arbitrary unprefixed vendor key (e.g. hex/opaque token) echoed by a 401 provider body.
	rawKey := "9f8e7d6c5b4a3210fedcba9876543210abcdef12"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"rejected credential ` + rawKey + ` on account"}}`))
	}))
	defer server.Close()

	pool := New(rawKey)
	client := pool.WrapClient(server.Client(), Bearer)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer placeholder")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), rawKey) {
		t.Fatalf("expected raw key to be scrubbed from 401 response body, got %q", string(body))
	}
	if !strings.Contains(string(body), "[redacted]") {
		t.Fatalf("expected [redacted] marker in 401 response body, got %q", string(body))
	}
}

func TestScrubReadCloserHandlesKeyAcrossChunkBoundary(t *testing.T) {
	rawKey := "gsk_0123456789abcdefghijklmnopqrstuvwxyz"
	payload := strings.Repeat("a", 4080) + rawKey + strings.Repeat("b", 100)
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Length": {"4220"}},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}
	redactKeyFromResponse(resp, rawKey)

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), rawKey) {
		t.Fatalf("expected key split across 4KiB read boundary to be scrubbed")
	}
	if !strings.Contains(string(got), "[redacted]") {
		t.Fatalf("expected [redacted] marker in scrubbed output")
	}
}

func TestSendScrubsExactAPIKeyFromTransportError(t *testing.T) {
	rawKey := "xai-0123456789+abc/def=ghi"
	sentinel := errors.New("dial failed: https://api.example.com/?key=" + url.QueryEscape(rawKey) + " raw=" + rawKey)
	pool := New(rawKey)

	_, err := pool.Send(context.Background(), func(string) (*http.Response, error) {
		return nil, sentinel
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !errors.Is(err, sentinel) {
		t.Fatal("expected redacted error to preserve Unwrap chain")
	}
	if strings.Contains(err.Error(), rawKey) || strings.Contains(err.Error(), url.QueryEscape(rawKey)) {
		t.Fatalf("expected raw and url-escaped key scrubbed from error, got %q", err.Error())
	}
}

func TestScrubReadCloserOneByteAtATimeAndPartialError(t *testing.T) {
	rawKey := "gsk_0123456789abcdefghijklmnopqrstuvwxyz"
	payload := "before " + rawKey + " after"
	// One byte at a time must never return (0, nil) or trigger io.ErrNoProgress.
	resp := &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     http.Header{},
		Body:       io.NopCloser(oneByteReader{r: strings.NewReader(payload)}),
	}
	redactKeyFromResponse(resp, rawKey)

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("expected clean read on one-byte chunks, got %v", err)
	}
	if string(got) != "before [redacted] after" {
		t.Fatalf("unexpected scrubbed output: %q", string(got))
	}

	// Non-EOF read error returned alongside bytes must still flush scrubbed bytes before the error.
	wantErr := errors.New("connection reset")
	resp2 := &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{},
		Body:       io.NopCloser(&dataThenErrReader{data: []byte("err " + rawKey + " tail"), err: wantErr}),
	}
	redactKeyFromResponse(resp2, rawKey)

	got2, err2 := io.ReadAll(resp2.Body)
	if !errors.Is(err2, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err2)
	}
	if string(got2) != "err [redacted] tail" {
		t.Fatalf("expected buffered bytes flushed before error, got %q", string(got2))
	}
}

type oneByteReader struct{ r io.Reader }

func (o oneByteReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return o.r.Read(p[:1])
}

type dataThenErrReader struct {
	data []byte
	err  error
	done bool
}

func (r *dataThenErrReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	n := copy(p, r.data)
	return n, r.err
}

func TestPoolDialScrubsExactAPIKeyFromUpgradeFailure(t *testing.T) {
	rawKey := "9f8e7d6c5b4a3210fedcba9876543210abcdef12"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid key " + rawKey))
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	pool := New(rawKey)
	_, resp, _, err := pool.Dial(context.Background(), nil, func(key string) (string, http.Header) {
		return wsURL + "/?key=" + key, nil
	})
	if err == nil {
		t.Fatal("expected websocket dial failure")
	}
	if strings.Contains(err.Error(), rawKey) {
		t.Fatalf("expected raw key scrubbed from dial error, got %q", err.Error())
	}
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(body), rawKey) {
			t.Fatalf("expected raw key scrubbed from dial response body, got %q", string(body))
		}
		if !strings.Contains(string(body), "[redacted]") {
			t.Fatalf("expected [redacted] in dial response body, got %q", string(body))
		}
	}
}

func TestSendScrubsBothResponseAndErrorWhenBothReturned(t *testing.T) {
	rawKey := "9f8e7d6c5b4a3210fedcba9876543210abcdef12"
	pool := New(rawKey)
	resp, err := pool.Send(context.Background(), func(key string) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("echo " + key)),
		}, errors.New("redirect stopped with " + key)
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), rawKey) {
		t.Fatalf("expected raw key scrubbed from error, got %q", err.Error())
	}
	if resp == nil || resp.Body == nil {
		t.Fatal("expected non-nil response")
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(body), rawKey) || !strings.Contains(string(body), "[redacted]") {
		t.Fatalf("expected response body scrubbed alongside error, got %q", string(body))
	}
}
