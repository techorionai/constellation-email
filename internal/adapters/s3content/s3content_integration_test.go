//go:build integration

package s3content_test

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/techorionai/constellation-email/internal/adapters/s3content"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent/inboundcontenttest"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

const (
	bucket = "inbound-mail-bucket"
	prefix = "mail/"
)

// I1: the contract suite of the content port with the S3 adapter and the
// MiniStack emulator. F1 to F7 pass. The adapter connects through a proxy, so
// that a case can stop the store. The test writes the objects with its own client
// and counts the requests of the adapter with the proxy.
func TestI1_ContentContractSuiteWithMiniStack(t *testing.T) {
	ctx := context.Background()
	ms := testserver.StartMiniStack(ctx, t)
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion("us-east-1"),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")))
	if err != nil {
		t.Fatal(err)
	}
	writer := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(ms.Endpoint())
		o.UsePathStyle = true
	})
	if _, err := writer.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	proxy := testserver.NewTCPProxy(t, ms.Addr)
	fetcher, err := s3content.New(ctx, s3content.Config{
		Bucket: bucket, Prefix: prefix, Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test",
		Endpoint: "http://" + proxy.Addr(), AllowInsecure: true,
		// R18: the test uses the default limit of 60 s. A short limit made F1 fail on a
		// host with a high load. No case needs a short limit.
		Timeout: s3content.DefaultTimeout,
	})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	inboundcontenttest.Run(t, inboundcontenttest.Harness{
		Fetcher: fetcher,
		Put: func(t *testing.T, data []byte) domain.ContentRef {
			t.Helper()
			n++
			key := fmt.Sprintf("%sobject-%d", prefix, n)
			if _, err := writer.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(data)}); err != nil {
				t.Fatalf("put the object: %v", err)
			}
			return domain.ContentRef{Provider: s3content.Provider, Location: bucket + "/" + key}
		},
		Missing: func(*testing.T) domain.ContentRef {
			return domain.ContentRef{Provider: s3content.Provider, Location: bucket + "/" + prefix + "does-not-exist"}
		},
		Foreign: func(*testing.T) []domain.ContentRef {
			return []domain.ContentRef{
				{Provider: "other", Location: bucket + "/" + prefix + "object-1"},
				{Provider: s3content.Provider, Location: "other-bucket/" + prefix + "object-1"},
				{Provider: s3content.Provider, Location: bucket + "/private/object-1"},
			}
		},
		Requests: proxy.Accepted,
		Stop: func(*testing.T) func() {
			proxy.Stop()
			return func() { _ = proxy.Start() }
		},
	})
}
