package objectstore

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// M20, D216: the signer against the worked examples of Amazon S3's
// "Signature Calculations for the Authorization Header" page, which use the
// documented example credentials and are not secrets.
func TestSignerAWSExamples(t *testing.T) {
	s := signer{
		accessKey: "AKIAIOSFODNN7EXAMPLE", secretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		region: "us-east-1", service: "s3",
	}
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name, method, url string
		header            map[string]string
		payloadHash       string
		signedHeaders     string
		signature         string
	}{
		{
			name: "get object with range", method: "GET", url: "https://examplebucket.s3.amazonaws.com/test.txt",
			header:        map[string]string{"Range": "bytes=0-9"},
			payloadHash:   emptyPayloadHash,
			signedHeaders: "host;range;x-amz-content-sha256;x-amz-date",
			signature:     "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			name: "put object with an encoded key", method: "PUT", url: "https://examplebucket.s3.amazonaws.com/test$file.text",
			header:        map[string]string{"Date": "Fri, 24 May 2013 00:00:00 GMT", "x-amz-storage-class": "REDUCED_REDUNDANCY"},
			payloadHash:   "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			signedHeaders: "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
			signature:     "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
		{
			name: "get bucket lifecycle", method: "GET", url: "https://examplebucket.s3.amazonaws.com/?lifecycle",
			payloadHash:   emptyPayloadHash,
			signedHeaders: "host;x-amz-content-sha256;x-amz-date",
			signature:     "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543",
		},
		{
			name: "list objects with two query parameters", method: "GET", url: "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J",
			payloadHash:   emptyPayloadHash,
			signedHeaders: "host;x-amz-content-sha256;x-amz-date",
			signature:     "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			s.sign(req, tc.payloadHash, now)
			want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request," +
				"SignedHeaders=" + tc.signedHeaders + ",Signature=" + tc.signature
			if got := req.Header.Get("Authorization"); got != want {
				t.Errorf("Authorization =\n %s\nwant\n %s", got, want)
			}
		})
	}
}

func TestUriEncode(t *testing.T) {
	for _, tc := range []struct {
		in    string
		slash bool
		want  string
	}{
		{"a/b-c_d.e~f", false, "a/b-c_d.e~f"},
		{"a/b", true, "a%2Fb"},
		{"test$file.text", false, "test%24file.text"},
		{"a b+c", false, "a%20b%2Bc"},
		{"é", false, "%C3%A9"},
	} {
		if got := uriEncode(tc.in, tc.slash); got != tc.want {
			t.Errorf("uriEncode(%q, %v) = %q, want %q", tc.in, tc.slash, got, tc.want)
		}
	}
}

func TestSignerNormalizesHeaderValues(t *testing.T) {
	s := signer{accessKey: "k", secretKey: "s", region: "r", service: "s3"}
	now := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	sign := func(v string) string {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", "http://h/x", nil)
		req.Header.Set("X-Amz-Meta-A", v)
		s.sign(req, emptyPayloadHash, now)
		return req.Header.Get("Authorization")
	}
	if a, b := sign("a  b"), sign(" a b "); a != b || !strings.Contains(a, "x-amz-meta-a") {
		t.Errorf("runs of spaces and edges must not change the signature:\n%s\n%s", a, b)
	}
}
