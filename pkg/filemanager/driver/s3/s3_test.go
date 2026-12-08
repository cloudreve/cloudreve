package s3

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

type stubSettings struct {
	setting.Provider
	siteURL *url.URL
}

func (s stubSettings) SiteURL(context.Context) *url.URL {
	return s.siteURL
}

type stubMime struct{}

func (stubMime) TypeByName(string) string {
	return "application/octet-stream"
}

func TestTokenPresignsContentTypeHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` +
				`<InitiateMultipartUploadResult>` +
				`<Bucket>test-bucket</Bucket>` +
				`<Key>uploads/1/test.docx</Key>` +
				`<UploadId>upload-123</UploadId>` +
				`</InitiateMultipartUploadResult>`))
		default:
			t.Errorf("unexpected S3 request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	siteURL, err := url.Parse("https://drive.example.com")
	require.NoError(t, err)

	policy := &ent.StoragePolicy{
		Type:       types.PolicyTypeS3,
		Server:     srv.URL,
		BucketName: "test-bucket",
		IsPrivate:  true,
		AccessKey:  "AKIAEXAMPLE",
		SecretKey:  "SECRETEXAMPLE",
		Settings: &types.PolicySetting{
			Region:           "us-east-1",
			ChunkSize:        5 << 20,
			S3ForcePathStyle: true,
		},
	}

	d, err := New(context.Background(), policy, stubSettings{siteURL: siteURL}, nil, logging.NewConsoleLogger(logging.LevelError), stubMime{})
	require.NoError(t, err)

	uri, err := fs.NewUriFromString("cloudreve://my/test.docx")
	require.NoError(t, err)

	expire := time.Now().Add(time.Hour)
	props := &fs.UploadProps{
		Uri:             uri,
		Size:            (5 << 20) + 128,
		SavePath:        "uploads/1/test.docx",
		UploadSessionID: "session-1",
		ExpireAt:        expire,
	}
	session := &fs.UploadSession{
		Props:          props,
		CallbackSecret: "secret-1",
	}
	req := &fs.UploadRequest{Props: props}

	cred, err := d.Token(context.Background(), session, req)
	require.NoError(t, err)
	require.Equal(t, "upload-123", cred.UploadID)
	require.Len(t, cred.UploadURLs, 2)

	for i, rawURL := range cred.UploadURLs {
		parsed, err := url.Parse(rawURL)
		require.NoError(t, err)
		signedHeaders := strings.Split(parsed.Query().Get("X-Amz-SignedHeaders"), ";")
		require.Contains(t, signedHeaders, "content-type", "chunk %d UploadPart URL must sign content-type", i)
		require.Contains(t, signedHeaders, "content-length", "chunk %d UploadPart URL must sign content-length", i)
		require.Contains(t, signedHeaders, "host", "chunk %d UploadPart URL must sign host", i)
		require.Empty(t, parsed.Query().Get("Content-Type"), "Content-Type must remain a signed header, not hoisted to query")
	}

	completeParsed, err := url.Parse(cred.CompleteURL)
	require.NoError(t, err)
	completeSignedHeaders := strings.Split(completeParsed.Query().Get("X-Amz-SignedHeaders"), ";")
	require.Contains(t, completeSignedHeaders, "content-type", "CompleteMultipartUpload URL must sign content-type")
	require.Contains(t, completeSignedHeaders, "host", "CompleteMultipartUpload URL must sign host")
	require.Empty(t, completeParsed.Query().Get("Content-Type"))
}
