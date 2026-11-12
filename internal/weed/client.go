package weed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client talks to a SeaweedFS master and its volume servers.
// It does not use the filer. A file id is an opaque needle address.
type Client struct {
	MasterURL    string
	Replication  string
	UsePublicURL bool
	HTTP         *http.Client
}

func New(masterURL, replication string, usePublicURL bool) *Client {
	if replication == "" {
		replication = "000"
	}
	return &Client{
		MasterURL:    strings.TrimRight(masterURL, "/"),
		Replication:  replication,
		UsePublicURL: usePublicURL,
		HTTP: &http.Client{
			CheckRedirect: forwardAuthorization,
		},
	}
}

// Assigned is one needle the master has reserved.
type Assigned struct {
	Fid  string
	URL  string
	Auth string
}

type assignResponse struct {
	Fid       string `json:"fid"`
	URL       string `json:"url"`
	PublicURL string `json:"publicUrl"`
	Auth      string `json:"auth"`
	Error     string `json:"error"`
	Count     int    `json:"count"`
}

// Assign reserves a file id in collection and returns the volume server that should receive the bytes.
func (c *Client) Assign(ctx context.Context, collection string, size int64) (Assigned, error) {
	u, err := url.Parse(c.MasterURL + "/dir/assign")
	if err != nil {
		return Assigned{}, err
	}
	q := u.Query()
	q.Set("count", "1")
	q.Set("replication", c.Replication)
	if collection != "" {
		q.Set("collection", collection)
	}
	if size > 0 {
		q.Set("dataSize", strconv.FormatInt(size, 10))
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		return Assigned{}, err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return Assigned{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Assigned{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Assigned{}, fmt.Errorf("assign: status %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var parsed assignResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return Assigned{}, fmt.Errorf("assign: %w", err)
	}
	if parsed.Error != "" {
		return Assigned{}, fmt.Errorf("assign: %s", parsed.Error)
	}
	if parsed.Fid == "" {
		return Assigned{}, fmt.Errorf("assign: empty file id")
	}
	host := parsed.URL
	if c.UsePublicURL && parsed.PublicURL != "" {
		host = parsed.PublicURL
	}
	auth := parsed.Auth
	if auth == "" {
		auth = bearerToken(resp.Header.Get("Authorization"))
	}
	return Assigned{Fid: parsed.Fid, URL: ensureHTTP(host), Auth: auth}, nil
}

// Upload writes body to the assigned needle. size is Content-Length.
func (c *Client) Upload(ctx context.Context, a Assigned, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, a.URL+"/"+a.Fid, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(body))
	if a.Auth != "" {
		req.Header.Set("Authorization", "Bearer "+a.Auth)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	slurp, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return fmt.Errorf("upload %s: status %d: %s", a.Fid, resp.StatusCode, bytes.TrimSpace(slurp))
}

// Download reads one needle. The caller already knows the expected size.
func (c *Client) Download(ctx context.Context, fid string) ([]byte, error) {
	if fid == "" {
		return nil, fmt.Errorf("download: empty file id")
	}
	loc, auth, err := c.lookup(ctx, fid)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc+"/"+fid, nil)
	if err != nil {
		return nil, err
	}
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (5<<30)+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: status %d: %s", fid, resp.StatusCode, bytes.TrimSpace(body))
	}
	if int64(len(body)) > 5<<30 {
		return nil, fmt.Errorf("download %s: needle exceeds 5 GiB", fid)
	}
	return body, nil
}

// Delete tombstones a needle. A missing needle is success.
func (c *Client) Delete(ctx context.Context, fid string) error {
	if fid == "" {
		return nil
	}
	loc, auth, err := c.lookup(ctx, fid)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, loc+"/"+fid, nil)
	if err != nil {
		return err
	}
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	return fmt.Errorf("delete %s: status %d", fid, resp.StatusCode)
}

// Ping checks the master health endpoint.
func (c *Client) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.MasterURL+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("master health: status %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) lookup(ctx context.Context, fid string) (string, string, error) {
	volumeID, _, ok := strings.Cut(fid, ",")
	if !ok || volumeID == "" {
		return "", "", fmt.Errorf("lookup: bad file id %q", fid)
	}
	u, err := url.Parse(c.MasterURL + "/dir/lookup")
	if err != nil {
		return "", "", err
	}
	q := u.Query()
	q.Set("volumeId", volumeID)
	q.Set("fileId", fid)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", "", err
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("lookup %s: status %d: %s", fid, resp.StatusCode, bytes.TrimSpace(body))
	}
	var parsed struct {
		Locations []struct {
			URL       string `json:"url"`
			PublicURL string `json:"publicUrl"`
		} `json:"locations"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", "", err
	}
	if parsed.Error != "" {
		return "", "", fmt.Errorf("lookup %s: %s", fid, parsed.Error)
	}
	if len(parsed.Locations) == 0 {
		return "", "", fmt.Errorf("lookup %s: no locations", fid)
	}
	host := parsed.Locations[0].URL
	if c.UsePublicURL && parsed.Locations[0].PublicURL != "" {
		host = parsed.Locations[0].PublicURL
	}
	return ensureHTTP(host), bearerToken(resp.Header.Get("Authorization")), nil
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func ensureHTTP(host string) string {
	if host == "" {
		return host
	}
	if strings.Contains(host, "://") {
		return strings.TrimRight(host, "/")
	}
	return "http://" + host
}

func bearerToken(header string) string {
	header = strings.TrimSpace(header)
	if len(header) > 7 && strings.EqualFold(header[:7], "bearer ") {
		return strings.TrimSpace(header[7:])
	}
	return header
}

func forwardAuthorization(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	if len(via) > 0 {
		if auth := via[0].Header.Get("Authorization"); auth != "" {
			req.Header.Set("Authorization", auth)
		}
	}
	return nil
}

// DeleteTimeout bounds a best-effort needle delete that happens after the
// object row is already committed.
func DeleteTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 30*time.Second)
}
