package weed

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Fake is an in-process master plus volume server for tests.
type Fake struct {
	Master *httptest.Server
	Volume *httptest.Server

	mu      sync.Mutex
	next    int
	blobs   map[string][]byte
	auth    string
	assigns int
	uploads int
	deletes int
}

func NewFake() *Fake {
	f := &Fake{blobs: map[string][]byte{}, auth: "test-token"}
	f.Volume = httptest.NewServer(http.HandlerFunc(f.serveVolume))
	f.Master = httptest.NewServer(http.HandlerFunc(f.serveMaster))
	return f
}

func (f *Fake) Close() {
	f.Master.Close()
	f.Volume.Close()
}

func (f *Fake) Blob(fid string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.blobs[fid]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), b...), true
}

func (f *Fake) Counts() (assigns, uploads, deletes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.assigns, f.uploads, f.deletes
}

func (f *Fake) serveMaster(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusOK)
	case r.URL.Path == "/dir/assign":
		f.mu.Lock()
		f.next++
		f.assigns++
		fid := "3," + strings.Repeat("0", 8-len(itoa(f.next))) + itoa(f.next) + "abcd"
		f.mu.Unlock()
		w.Header().Set("Authorization", "Bearer "+f.auth)
		_ = json.NewEncoder(w).Encode(assignResponse{
			Fid:       fid,
			URL:       strings.TrimPrefix(f.Volume.URL, "http://"),
			PublicURL: strings.TrimPrefix(f.Volume.URL, "http://"),
			Auth:      f.auth,
			Count:     1,
		})
	case r.URL.Path == "/dir/lookup":
		w.Header().Set("Authorization", "Bearer "+f.auth)
		host := strings.TrimPrefix(f.Volume.URL, "http://")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"locations": []map[string]string{{"url": host, "publicUrl": host}},
		})
	default:
		http.NotFound(w, r)
	}
}

func (f *Fake) serveVolume(w http.ResponseWriter, r *http.Request) {
	fid := strings.TrimPrefix(r.URL.Path, "/")
	if r.Header.Get("Authorization") != "Bearer "+f.auth {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.blobs[fid] = body
		f.uploads++
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"size":0}`))
	case http.MethodDelete:
		f.mu.Lock()
		delete(f.blobs, fid)
		f.deletes++
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		f.mu.Lock()
		body, ok := f.blobs[fid]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	default:
		http.NotFound(w, r)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
