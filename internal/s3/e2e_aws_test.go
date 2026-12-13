package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

func TestAWSClientCreateBucketAndPutObject(t *testing.T) {
	srv, st := startServer(t, "us-east-1")
	ctx := context.Background()
	client := awsClient(t, srv.URL, "us-east-1")

	_, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("hello.txt"),
		Body:   strings.NewReader("hello"),
	})
	if code := apiCode(err); code != "NoSuchBucket" {
		t.Fatalf("put before create: code %q err %v", code, err)
	}

	created, err := client.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String("photos")})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(created.Location) != "/photos" {
		t.Fatalf("location %q", aws.ToString(created.Location))
	}
	ok, err := st.BucketExists("photos")
	if err != nil || !ok {
		t.Fatalf("bucket exists %v err %v", ok, err)
	}

	_, err = client.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String("photos")})
	var owned *types.BucketAlreadyOwnedByYou
	if !errors.As(err, &owned) {
		t.Fatalf("duplicate create: %v", err)
	}

	_, err = client.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String("a..b")})
	if code := apiCode(err); code != "InvalidBucketName" {
		t.Fatalf("invalid name: code %q err %v", code, err)
	}

	_, err = client.CreateBucket(ctx, &awss3.CreateBucketInput{
		Bucket: aws.String("west"),
		CreateBucketConfiguration: &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraintUsWest2,
		},
	})
	if code := apiCode(err); code != "InvalidLocationConstraint" {
		t.Fatalf("location: code %q err %v", code, err)
	}
	if ok, err := st.BucketExists("west"); err != nil || ok {
		t.Fatalf("rejected bucket stored: %v err %v", ok, err)
	}

	_, err = client.CreateBucket(ctx, &awss3.CreateBucketInput{
		Bucket:                     aws.String("locked"),
		ObjectLockEnabledForBucket: aws.Bool(true),
	})
	if code := apiCode(err); code != "NotImplemented" {
		t.Fatalf("object lock: code %q err %v", code, err)
	}

	body := "hello"
	out, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String("photos"),
		Key:         aws.String("hello.txt"),
		Body:        strings.NewReader(body),
		ContentType: aws.String("text/plain"),
		Metadata:    map[string]string{"author": "ada"},
		Tagging:     aws.String("color=blue"),
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := md5.Sum([]byte(body))
	wantETag := `"` + hex.EncodeToString(sum[:]) + `"`
	if aws.ToString(out.ETag) != wantETag {
		t.Fatalf("etag %q", aws.ToString(out.ETag))
	}
	obj, err := st.Object("photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if obj.ContentType != "text/plain" || obj.UserMetadata["Author"] != "ada" || obj.Tags["color"] != "blue" || obj.Size != int64(len(body)) {
		t.Fatalf("object %+v", obj)
	}

	// The read path answers for the write path: read the object back through
	// the SDK and compare every stored header to the bytes.
	got, err := client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Body.Close()
	slurp, err := io.ReadAll(got.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(slurp) != body {
		t.Fatalf("get body %q", slurp)
	}
	if aws.ToString(got.ContentType) != "text/plain" {
		t.Fatalf("get content type %q", aws.ToString(got.ContentType))
	}
	if aws.ToString(got.ETag) != wantETag {
		t.Fatalf("get etag %q", aws.ToString(got.ETag))
	}
	if aws.ToInt64(got.ContentLength) != int64(len(body)) {
		t.Fatalf("get content length %d", aws.ToInt64(got.ContentLength))
	}
	if got.Metadata["author"] != "ada" {
		t.Fatalf("get metadata %v", got.Metadata)
	}

	_, err = client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String("photos"),
		Key:         aws.String("hello.txt"),
		Body:        strings.NewReader(body),
		IfNoneMatch: aws.String("*"),
	})
	if code := apiCode(err); code != "PreconditionFailed" {
		t.Fatalf("if-none-match: code %q err %v", code, err)
	}

	next := "hello!"
	out, err = client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("hello.txt"),
		Body:   strings.NewReader(next),
	})
	if err != nil {
		t.Fatal(err)
	}
	nextSum := md5.Sum([]byte(next))
	if aws.ToString(out.ETag) != `"`+hex.EncodeToString(nextSum[:])+`"` {
		t.Fatalf("overwrite etag %q", aws.ToString(out.ETag))
	}
	got, err = client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(got.Body)
	got.Body.Close()
	if string(slurp) != next {
		t.Fatalf("overwrite body %q", slurp)
	}

	empty, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("empty"),
		Body:   strings.NewReader(""),
	})
	if err != nil {
		t.Fatal(err)
	}
	emptySum := md5.Sum(nil)
	if aws.ToString(empty.ETag) != `"`+hex.EncodeToString(emptySum[:])+`"` {
		t.Fatalf("empty etag %q", aws.ToString(empty.ETag))
	}

	_, err = client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("missing.txt"),
	})
	if code := apiCode(err); code != "NoSuchKey" {
		t.Fatalf("missing key: code %q err %v", code, err)
	}
}

func TestAWSClientCopyObject(t *testing.T) {
	srv, st := startServer(t, "us-east-1")
	ctx := context.Background()
	client := awsClient(t, srv.URL, "us-east-1")
	if _, err := client.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String("photos")}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String("photos"),
		Key:         aws.String("hello.txt"),
		Body:        strings.NewReader("hello"),
		ContentType: aws.String("text/plain"),
		Metadata:    map[string]string{"author": "ada"},
		Tagging:     aws.String("color=blue"),
	}); err != nil {
		t.Fatal(err)
	}

	out, err := client.CopyObject(ctx, &awss3.CopyObjectInput{
		Bucket:            aws.String("photos"),
		Key:               aws.String("kept.txt"),
		CopySource:        aws.String("/photos/hello.txt"),
		MetadataDirective: types.MetadataDirectiveCopy,
		ContentType:       aws.String("application/ignored"),
		Metadata:          map[string]string{"other": "no"},
		Tagging:           aws.String("color=red"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.CopyObjectResult == nil || aws.ToString(out.CopyObjectResult.ETag) == "" {
		t.Fatalf("copy result %+v", out.CopyObjectResult)
	}
	kept, err := st.Object("photos", "kept.txt")
	if err != nil {
		t.Fatal(err)
	}
	if kept.ContentType != "text/plain" || kept.UserMetadata["Author"] != "ada" || kept.UserMetadata["Other"] != "" || kept.Tags["color"] != "blue" {
		t.Fatalf("sdk copy kept request headers %+v", kept)
	}
	got, err := client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("kept.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ := io.ReadAll(got.Body)
	got.Body.Close()
	if string(slurp) != "hello" {
		t.Fatalf("copied bytes %q", slurp)
	}

	if _, err := client.CopyObject(ctx, &awss3.CopyObjectInput{
		Bucket:            aws.String("photos"),
		Key:               aws.String("replaced.txt"),
		CopySource:        aws.String("/photos/hello.txt"),
		MetadataDirective: types.MetadataDirectiveReplace,
		TaggingDirective:  types.TaggingDirectiveReplace,
		ContentType:       aws.String("image/png"),
		Metadata:          map[string]string{"title": "x"},
		Tagging:           aws.String("color=red"),
	}); err != nil {
		t.Fatal(err)
	}
	replaced, err := st.Object("photos", "replaced.txt")
	if err != nil {
		t.Fatal(err)
	}
	if replaced.ContentType != "image/png" || replaced.UserMetadata["Title"] != "x" || replaced.UserMetadata["Author"] != "" || replaced.Tags["color"] != "red" {
		t.Fatalf("sdk replace %+v", replaced)
	}
}

func TestAWSClientCreateBucketInRegion(t *testing.T) {
	srv, st := startServer(t, "eu-central-1")
	ctx := context.Background()
	client := awsClient(t, srv.URL, "eu-central-1")

	_, err := client.CreateBucket(ctx, &awss3.CreateBucketInput{
		Bucket: aws.String("photos"),
		CreateBucketConfiguration: &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraintEuCentral1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ok, err := st.BucketExists("photos")
	if err != nil || !ok {
		t.Fatalf("bucket exists %v err %v", ok, err)
	}

	_, err = client.CreateBucket(ctx, &awss3.CreateBucketInput{
		Bucket: aws.String("other"),
		CreateBucketConfiguration: &types.CreateBucketConfiguration{
			LocationConstraint: types.BucketLocationConstraintUsWest2,
		},
	})
	if code := apiCode(err); code != "InvalidLocationConstraint" {
		t.Fatalf("wrong region: code %q err %v", code, err)
	}
}

func TestAWSClientPresignSevenDays(t *testing.T) {
	srv, _ := startServer(t, "us-east-1")
	ctx := context.Background()
	client := awsClient(t, srv.URL, "us-east-1")
	if _, err := client.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String("photos")}); err != nil {
		t.Fatal(err)
	}
	presigner := awss3.NewPresignClient(client)
	signed, err := presigner.PresignPutObject(ctx, &awss3.PutObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("week.txt"),
	}, func(o *awss3.PresignOptions) {
		o.Expires = 7 * 24 * time.Hour
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("X-Amz-Expires") != "604800" {
		t.Fatalf("expires %q url %s", parsed.Query().Get("X-Amz-Expires"), signed.URL)
	}

	h := srv.Config.Handler.(*Handler)
	tooLong, err := url.Parse(signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := tooLong.Query()
	q.Set("X-Amz-Expires", "604801")
	tooLong.RawQuery = q.Encode()
	h.Now = time.Now
	resp := replayPresign(t, signed.Method, tooLong.String(), signed.SignedHeader, []byte("nope"))
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "SignatureDoesNotMatch") {
		t.Fatalf("over cap %d %s", resp.StatusCode, body)
	}

	h.Now = func() time.Time { return time.Now().Add(6 * 24 * time.Hour) }
	payload := []byte("week")
	resp = replayPresign(t, signed.Method, signed.URL, signed.SignedHeader, payload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("six days %d %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()

	// The object written by the presigned URL reads back through the SDK.
	// The handler clock returns to the real time first: the SDK signs with
	// its own clock, and the future-shifted handler rejects header auth.
	h.Now = time.Now
	got, err := client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("week.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ := io.ReadAll(got.Body)
	got.Body.Close()
	if string(slurp) != string(payload) {
		t.Fatalf("week bytes %q", slurp)
	}

	h.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	resp = replayPresign(t, signed.Method, signed.URL, signed.SignedHeader, []byte("late"))
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "RequestTimeTooSkewed") {
		t.Fatalf("expired %d %s", resp.StatusCode, body)
	}
	h.Now = time.Now
	got, err = client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("week.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(got.Body)
	got.Body.Close()
	if string(slurp) != string(payload) {
		t.Fatalf("expired overwrite %q", slurp)
	}
}

// A presigned GetObject is the read feature handed to a client that cannot
// sign headers: one URL, no Authorization, a plain fetch.
func TestAWSClientPresignedGetObject(t *testing.T) {
	srv, _ := startServer(t, "us-east-1")
	ctx := context.Background()
	client := awsClient(t, srv.URL, "us-east-1")
	if _, err := client.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String("photos")}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String("photos"),
		Key:         aws.String("shared.txt"),
		Body:        strings.NewReader("shared"),
		ContentType: aws.String("text/plain"),
	}); err != nil {
		t.Fatal(err)
	}
	presigner := awss3.NewPresignClient(client)
	signed, err := presigner.PresignGetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String("photos"),
		Key:    aws.String("shared.txt"),
	}, func(o *awss3.PresignOptions) {
		o.Expires = time.Hour
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	slurp, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(slurp) != "shared" {
		t.Fatalf("presigned get %d %q", resp.StatusCode, slurp)
	}
	if resp.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("presigned content type %q", resp.Header.Get("Content-Type"))
	}

	// Tampering with the signed URL invalidates it.
	tampered, err := url.Parse(signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := tampered.Query()
	q.Set("X-Amz-Expires", "604801")
	tampered.RawQuery = q.Encode()
	resp, err = http.Get(tampered.String())
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "SignatureDoesNotMatch") {
		t.Fatalf("tampered %d %s", resp.StatusCode, body)
	}
}

func replayPresign(t *testing.T, method, rawURL string, signed http.Header, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = req.URL.Host
	req.ContentLength = int64(len(body))
	for key, vals := range signed {
		if strings.EqualFold(key, "Host") {
			if len(vals) > 0 {
				req.Host = vals[0]
			}
			continue
		}
		for _, v := range vals {
			req.Header.Add(key, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func awsClient(t *testing.T, endpoint, region string) *awss3.Client {
	t.Helper()
	cfg, err := config.LoadDefaultConfig(context.Background(),
		config.WithRegion(region),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("solo", "soloseekret", "")),
	)
	if err != nil {
		t.Fatal(err)
	}
	return awss3.NewFromConfig(cfg, func(o *awss3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
		// Default checksums are CRC32 over an aws-chunked body. Neither is
		// implemented; checksums travel as x-amz-checksum-sha256 when sent.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
}

func apiCode(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}
