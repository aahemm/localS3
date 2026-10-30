package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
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
	"github.com/jackc/pgx/v5"

	"github.com/aahemm/SoloS3/internal/testutil"
)

func TestAWSClientCreateBucketAndPutObject(t *testing.T) {
	const dbName = "solos3_aws"
	srv, fake, db := startServer(t, dbName, "us-east-1")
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
	ok, err := db.BucketExists(ctx, "photos")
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
	if ok, err := db.BucketExists(ctx, "west"); err != nil || ok {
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
	obj, err := db.GetObject(ctx, "photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	sha := sha256.Sum256([]byte(body))
	if obj.ContentType != "text/plain" || obj.UserMetadata["Author"] != "ada" || obj.Tags["color"] != "blue" || obj.Size != int64(len(body)) || obj.ETag != hex.EncodeToString(sum[:]) {
		t.Fatalf("object %+v", obj)
	}
	if obj.ChecksumSHA256 != base64.StdEncoding.EncodeToString(sha[:]) {
		t.Fatalf("checksum %q", obj.ChecksumSHA256)
	}
	fid := chunkFid(t, dbName, "photos", "hello.txt")
	got, found := fake.Blob(fid)
	if !found || string(got) != body {
		t.Fatalf("needle %q found %v", got, found)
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
	fid = chunkFid(t, dbName, "photos", "hello.txt")
	got, found = fake.Blob(fid)
	if !found || string(got) != next {
		t.Fatalf("overwrite needle %q found %v", got, found)
	}
	assigns, uploads, deletes := fake.Counts()
	if assigns != 2 || uploads != 2 || deletes != 1 {
		t.Fatalf("weed assigns %d uploads %d deletes %d", assigns, uploads, deletes)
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
}

func TestAWSClientCopyObject(t *testing.T) {
	srv, _, db := startServer(t, "solos3_aws_copy", "us-east-1")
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
	kept, err := db.GetObject(ctx, "photos", "kept.txt")
	if err != nil {
		t.Fatal(err)
	}
	if kept.ContentType != "text/plain" || kept.UserMetadata["Author"] != "ada" || kept.UserMetadata["Other"] != "" || kept.Tags["color"] != "blue" {
		t.Fatalf("sdk copy kept request headers %+v", kept)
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
	replaced, err := db.GetObject(ctx, "photos", "replaced.txt")
	if err != nil {
		t.Fatal(err)
	}
	if replaced.ContentType != "image/png" || replaced.UserMetadata["Title"] != "x" || replaced.UserMetadata["Author"] != "" || replaced.Tags["color"] != "red" {
		t.Fatalf("sdk replace %+v", replaced)
	}
}

func TestAWSClientCreateBucketInRegion(t *testing.T) {
	srv, _, db := startServer(t, "solos3_aws_eu", "eu-central-1")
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
	ok, err := db.BucketExists(ctx, "photos")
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
	const dbName = "solos3_aws_presign"
	srv, fake, db := startServer(t, dbName, "us-east-1")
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
	obj, err := db.GetObject(ctx, "photos", "week.txt")
	if err != nil || obj.Size != int64(len(payload)) {
		t.Fatalf("object %+v err %v", obj, err)
	}
	fid := chunkFid(t, dbName, "photos", "week.txt")
	got, found := fake.Blob(fid)
	if !found || string(got) != string(payload) {
		t.Fatalf("needle %q found %v", got, found)
	}

	h.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	resp = replayPresign(t, signed.Method, signed.URL, signed.SignedHeader, []byte("late"))
	body = readAll(t, resp)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "RequestTimeTooSkewed") {
		t.Fatalf("expired %d %s", resp.StatusCode, body)
	}
	obj, err = db.GetObject(ctx, "photos", "week.txt")
	if err != nil || obj.Size != int64(len(payload)) {
		t.Fatalf("expired overwrite %+v err %v", obj, err)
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
		// Default checksums are CRC32 over an aws-chunked body. PutObject does not require one.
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

func chunkFid(t *testing.T, dbName, bucket, key string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testutil.DSN(t, dbName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	var fid string
	if err := conn.QueryRow(ctx, `SELECT fid FROM chunks WHERE bucket = $1 AND key = $2`, bucket, key).Scan(&fid); err != nil {
		t.Fatal(err)
	}
	return fid
}
