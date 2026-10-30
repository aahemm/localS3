// Package sigv4 verifies AWS Signature Version 4 authorization headers.
package sigv4

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"net/textproto"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	algorithm         = "AWS4-HMAC-SHA256"
	emptySHA          = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	maxPresignSeconds = 604800 // 7 days, the S3 maximum for X-Amz-Expires
)

var (
	ErrMissingAuth      = errors.New("missing authorization")
	ErrInvalidAccessKey = errors.New("unknown access key")
	ErrSignature        = errors.New("signature mismatch")
	ErrSkew             = errors.New("request time skewed")
	ErrUnsignedHeader   = errors.New("unsigned x-amz header")
	ErrBadAuth          = errors.New("malformed authorization")
	ErrBadDate          = errors.New("malformed amz date")
	ErrRegion           = errors.New("credential region mismatch")
)

// Keys maps an access key id to its secret.
type Keys map[string]string

// Verify checks Authorization (header or presigned query) against keys.
// region is the only region this server accepts in the credential scope.
// Header auth must be within skew of X-Amz-Date. A presigned URL stays valid
// from X-Amz-Date until X-Amz-Date plus X-Amz-Expires, which can be 7 days.
func Verify(r *http.Request, keys Keys, region string, now time.Time, skew time.Duration) error {
	auth, err := parseAuth(r)
	if err != nil {
		return err
	}
	secret, ok := keys[auth.accessKey]
	if !ok {
		return ErrInvalidAccessKey
	}
	if auth.region != region || auth.service != "s3" || auth.terminator != "aws4_request" {
		return ErrRegion
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		amzDate = r.URL.Query().Get("X-Amz-Date")
	}
	reqTime, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return ErrBadDate
	}
	if auth.date != reqTime.UTC().Format("20060102") {
		return ErrBadDate
	}
	if err := checkTime(auth, reqTime, now, skew); err != nil {
		return err
	}
	if !contains(auth.signedHeaders, "host") {
		return ErrBadAuth
	}
	for name := range r.Header {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-amz-") && !contains(auth.signedHeaders, lower) {
			return ErrUnsignedHeader
		}
	}

	canonical := canonicalRequest(r, auth)
	stringToSign := strings.Join([]string{
		algorithm,
		amzDate,
		auth.scope(),
		hex.EncodeToString(hash([]byte(canonical))),
	}, "\n")
	expected := hex.EncodeToString(hmacSHA(signingKey(secret, auth.date, auth.region, auth.service), stringToSign))
	if subtle.ConstantTimeCompare([]byte(expected), []byte(auth.signature)) != 1 {
		return ErrSignature
	}
	return nil
}

// PayloadHash returns the x-amz-content-sha256 value the client declared.
func PayloadHash(r *http.Request) string {
	if v := r.Header.Get("X-Amz-Content-Sha256"); v != "" {
		return v
	}
	return r.URL.Query().Get("X-Amz-Content-Sha256")
}

type parsed struct {
	accessKey     string
	date          string
	region        string
	service       string
	terminator    string
	signedHeaders []string
	signature     string
	expires       int64
	queryAuth     bool
}

func (p parsed) scope() string {
	return p.date + "/" + p.region + "/" + p.service + "/" + p.terminator
}

func parseAuth(r *http.Request) (parsed, error) {
	header := r.Header.Get("Authorization")
	if header != "" {
		return parseHeader(header)
	}
	q := r.URL.Query()
	if q.Get("X-Amz-Algorithm") == "" && q.Get("X-Amz-Signature") == "" {
		return parsed{}, ErrMissingAuth
	}
	if q.Get("X-Amz-Algorithm") != algorithm {
		return parsed{}, ErrBadAuth
	}
	p, err := parseCredential(q.Get("X-Amz-Credential"))
	if err != nil {
		return parsed{}, err
	}
	p.signedHeaders = splitSigned(q.Get("X-Amz-SignedHeaders"))
	p.signature = q.Get("X-Amz-Signature")
	p.queryAuth = true
	if p.signature == "" || len(p.signedHeaders) == 0 {
		return parsed{}, ErrBadAuth
	}
	exp := q.Get("X-Amz-Expires")
	n, err := parseInt(exp)
	if err != nil || n < 1 || n > maxPresignSeconds {
		return parsed{}, ErrBadAuth
	}
	p.expires = n
	return p, nil
}

// checkTime applies the header-auth skew window, or the presigned lifetime.
// A presigned X-Amz-Date may be skew in the future. It may be days in the past,
// as long as now is not after X-Amz-Date plus X-Amz-Expires.
func checkTime(auth parsed, reqTime, now time.Time, skew time.Duration) error {
	now = now.UTC()
	reqTime = reqTime.UTC()
	if !auth.queryAuth {
		if abs(now.Sub(reqTime)) > skew {
			return ErrSkew
		}
		return nil
	}
	if reqTime.After(now.Add(skew)) {
		return ErrSkew
	}
	deadline := reqTime.Add(time.Duration(auth.expires) * time.Second)
	if now.After(deadline) {
		return ErrSkew
	}
	return nil
}

func parseHeader(header string) (parsed, error) {
	rest, ok := strings.CutPrefix(header, algorithm+" ")
	if !ok {
		return parsed{}, ErrBadAuth
	}
	parts := splitAuthParts(rest)
	var cred, signed, sig string
	for _, part := range parts {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return parsed{}, ErrBadAuth
		}
		switch strings.TrimSpace(k) {
		case "Credential":
			cred = v
		case "SignedHeaders":
			signed = v
		case "Signature":
			sig = v
		default:
			return parsed{}, ErrBadAuth
		}
	}
	p, err := parseCredential(cred)
	if err != nil {
		return parsed{}, err
	}
	p.signedHeaders = splitSigned(signed)
	p.signature = sig
	if p.signature == "" || len(p.signedHeaders) == 0 {
		return parsed{}, ErrBadAuth
	}
	return p, nil
}

func parseCredential(cred string) (parsed, error) {
	parts := strings.Split(cred, "/")
	if len(parts) != 5 || parts[0] == "" {
		return parsed{}, ErrBadAuth
	}
	return parsed{
		accessKey:  parts[0],
		date:       parts[1],
		region:     parts[2],
		service:    parts[3],
		terminator: parts[4],
	}, nil
}

func splitAuthParts(s string) []string {
	var parts []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

func splitSigned(s string) []string {
	if s == "" {
		return nil
	}
	raw := strings.Split(s, ";")
	out := make([]string, 0, len(raw))
	for _, h := range raw {
		h = strings.TrimSpace(strings.ToLower(h))
		if h != "" {
			out = append(out, h)
		}
	}
	return out
}

func canonicalRequest(r *http.Request, auth parsed) string {
	uri := r.URL.EscapedPath()
	if uri == "" {
		uri = "/"
	}
	payload := PayloadHash(r)
	if payload == "" {
		if auth.queryAuth {
			payload = "UNSIGNED-PAYLOAD"
		} else {
			payload = emptySHA
		}
	}
	return strings.Join([]string{
		r.Method,
		uri,
		canonicalQuery(r, auth.queryAuth),
		canonicalHeaders(r, auth.signedHeaders),
		strings.Join(auth.signedHeaders, ";"),
		payload,
	}, "\n")
}

func canonicalQuery(r *http.Request, queryAuth bool) string {
	q := r.URL.Query()
	type pair struct{ k, v string }
	var pairs []pair
	for key, vals := range q {
		if queryAuth && strings.EqualFold(key, "X-Amz-Signature") {
			continue
		}
		if len(vals) == 0 {
			pairs = append(pairs, pair{uriEncode(key, true), ""})
			continue
		}
		cp := append([]string(nil), vals...)
		sort.Strings(cp)
		for _, v := range cp {
			pairs = append(pairs, pair{uriEncode(key, true), uriEncode(v, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k == pairs[j].k {
			return pairs[i].v < pairs[j].v
		}
		return pairs[i].k < pairs[j].k
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

func canonicalHeaders(r *http.Request, signed []string) string {
	var b strings.Builder
	for _, name := range signed {
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(headerValue(r, name))
		b.WriteByte('\n')
	}
	return b.String()
}

func headerValue(r *http.Request, name string) string {
	if name == "host" {
		return collapse(r.Host)
	}
	vals := r.Header.Values(textproto.CanonicalMIMEHeaderKey(name))
	for i := range vals {
		vals[i] = collapse(vals[i])
	}
	return strings.Join(vals, ",")
}

func collapse(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func uriEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if unreserved(c) || (c == '/' && !encodeSlash) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexUpper(c >> 4))
		b.WriteByte(hexUpper(c & 0x0f))
	}
	return b.String()
}

func unreserved(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~'
}

func hexUpper(v byte) byte {
	const digits = "0123456789ABCDEF"
	return digits[v]
}

func signingKey(secret, date, region, service string) []byte {
	k := hmacSHA([]byte("AWS4"+secret), date)
	k = hmacSHA(k, region)
	k = hmacSHA(k, service)
	return hmacSHA(k, "aws4_request")
}

func hmacSHA(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(data))
	return m.Sum(nil)
}

func hash(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func abs(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// Sign sets X-Amz-Date, X-Amz-Content-Sha256, and Authorization on r.
// payloadHash is the literal x-amz-content-sha256 value, usually UNSIGNED-PAYLOAD
// or the hex SHA256 of the body. Every x-amz-* header already on r is signed.
func Sign(r *http.Request, accessKey, secret, region, payloadHash string, now time.Time) {
	amz := now.UTC().Format("20060102T150405Z")
	date := now.UTC().Format("20060102")
	r.Header.Set("X-Amz-Date", amz)
	r.Header.Set("X-Amz-Content-Sha256", payloadHash)
	names := []string{"host"}
	for k := range r.Header {
		lower := strings.ToLower(k)
		if strings.HasPrefix(lower, "x-amz-") {
			names = append(names, lower)
		}
	}
	sort.Strings(names)
	names = unique(names)
	auth := parsed{
		accessKey:     accessKey,
		date:          date,
		region:        region,
		service:       "s3",
		terminator:    "aws4_request",
		signedHeaders: names,
	}
	canonical := canonicalRequest(r, auth)
	stringToSign := strings.Join([]string{
		algorithm,
		amz,
		auth.scope(),
		hex.EncodeToString(hash([]byte(canonical))),
	}, "\n")
	sig := hex.EncodeToString(hmacSHA(signingKey(secret, date, region, "s3"), stringToSign))
	r.Header.Set("Authorization", algorithm+
		" Credential="+accessKey+"/"+auth.scope()+
		", SignedHeaders="+strings.Join(names, ";")+
		", Signature="+sig)
}

// Presign writes a query-string signature on r and removes header auth.
// expires is X-Amz-Expires in seconds, from 1 through 7 days.
// payloadHash is the X-Amz-Content-Sha256 query value, usually UNSIGNED-PAYLOAD.
func Presign(r *http.Request, accessKey, secret, region, payloadHash string, expires int64, now time.Time) error {
	if expires < 1 || expires > maxPresignSeconds {
		return ErrBadAuth
	}
	if payloadHash == "" {
		payloadHash = "UNSIGNED-PAYLOAD"
	}
	if r.URL == nil {
		return ErrBadAuth
	}
	if r.Host == "" {
		r.Host = r.URL.Host
	}
	amz := now.UTC().Format("20060102T150405Z")
	date := now.UTC().Format("20060102")
	r.Header.Del("Authorization")
	r.Header.Del("X-Amz-Date")
	r.Header.Del("X-Amz-Content-Sha256")
	names := []string{"host"}
	for k := range r.Header {
		lower := strings.ToLower(k)
		if strings.HasPrefix(lower, "x-amz-") {
			names = append(names, lower)
		}
	}
	sort.Strings(names)
	names = unique(names)
	q := r.URL.Query()
	q.Del("X-Amz-Signature")
	q.Set("X-Amz-Algorithm", algorithm)
	q.Set("X-Amz-Credential", accessKey+"/"+date+"/"+region+"/s3/aws4_request")
	q.Set("X-Amz-Date", amz)
	q.Set("X-Amz-Expires", strconv.FormatInt(expires, 10))
	q.Set("X-Amz-SignedHeaders", strings.Join(names, ";"))
	q.Set("X-Amz-Content-Sha256", payloadHash)
	r.URL.RawQuery = q.Encode()
	auth := parsed{
		accessKey:     accessKey,
		date:          date,
		region:        region,
		service:       "s3",
		terminator:    "aws4_request",
		signedHeaders: names,
		queryAuth:     true,
		expires:       expires,
	}
	canonical := canonicalRequest(r, auth)
	stringToSign := strings.Join([]string{
		algorithm,
		amz,
		auth.scope(),
		hex.EncodeToString(hash([]byte(canonical))),
	}, "\n")
	sig := hex.EncodeToString(hmacSHA(signingKey(secret, date, region, "s3"), stringToSign))
	q.Set("X-Amz-Signature", sig)
	r.URL.RawQuery = q.Encode()
	return nil
}

func unique(sorted []string) []string {
	if len(sorted) == 0 {
		return sorted
	}
	out := sorted[:1]
	for _, s := range sorted[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

func parseInt(s string) (int64, error) {
	return strconv.ParseInt(s, 10, 64)
}
