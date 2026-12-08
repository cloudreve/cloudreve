package driver_test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/cos"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/ks3"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/obs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/oss"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver/s3"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

type testEntity struct {
	source string
}

func (e *testEntity) ID() int                       { return 1 }
func (e *testEntity) Type() types.EntityType        { return types.EntityTypeVersion }
func (e *testEntity) Size() int64                   { return 128 }
func (e *testEntity) UpdatedAt() time.Time          { return time.Now() }
func (e *testEntity) CreatedAt() time.Time          { return time.Now() }
func (e *testEntity) Source() string                { return e.source }
func (e *testEntity) ReferenceCount() int           { return 1 }
func (e *testEntity) PolicyID() int                 { return 1 }
func (e *testEntity) UploadSessionID() *uuid.UUID   { return nil }
func (e *testEntity) CreatedBy() *ent.User          { return nil }
func (e *testEntity) Model() *ent.Entity            { return nil }
func (e *testEntity) Props() *types.EntityProps     { return nil }
func (e *testEntity) Encrypted() bool               { return false }

func TestDriversPresignHeadMethod(t *testing.T) {
	ctx := context.Background()
	l := logging.NewConsoleLogger(logging.LevelError)
	entity := &testEntity{source: "shows/tvshow.nfo"}
	expire := time.Now().Add(time.Hour)

	plainArgs := func(method string) *driver.GetSourceArgs {
		return &driver.GetSourceArgs{
			Expire: &expire,
			Method: method,
		}
	}
	downloadArgs := func(method string) *driver.GetSourceArgs {
		return &driver.GetSourceArgs{
			Expire:      &expire,
			IsDownload:  true,
			Speed:       200000,
			DisplayName: "tvshow.nfo",
			Method:      method,
		}
	}

	t.Run("S3", func(t *testing.T) {
		policy := &ent.StoragePolicy{
			Type:       types.PolicyTypeS3,
			Server:     "https://s3.us-east-1.amazonaws.com",
			BucketName: "test-bucket",
			IsPrivate:  true,
			AccessKey:  "AKIAEXAMPLE",
			SecretKey:  "SECRETEXAMPLE",
			Settings: &types.PolicySetting{
				Region:           "us-east-1",
				S3ForcePathStyle: true,
			},
		}
		h, err := s3.New(ctx, policy, nil, nil, l, nil)
		require.NoError(t, err)

		// Same non-download args must still produce distinct signatures for GET vs HEAD.
		getPlain, err := h.Source(ctx, entity, plainArgs(http.MethodGet))
		require.NoError(t, err)
		headPlain, err := h.Source(ctx, entity, plainArgs(http.MethodHead))
		require.NoError(t, err)
		getPlainURL, err := url.Parse(getPlain)
		require.NoError(t, err)
		headPlainURL, err := url.Parse(headPlain)
		require.NoError(t, err)
		require.NotEmpty(t, headPlainURL.Query().Get("X-Amz-Signature"))
		require.NotEqual(t, getPlainURL.Query().Get("X-Amz-Signature"), headPlainURL.Query().Get("X-Amz-Signature"))

		getURL, err := h.Source(ctx, entity, downloadArgs(http.MethodGet))
		require.NoError(t, err)
		headURL, err := h.Source(ctx, entity, downloadArgs(http.MethodHead))
		require.NoError(t, err)
		getParsed, err := url.Parse(getURL)
		require.NoError(t, err)
		headParsed, err := url.Parse(headURL)
		require.NoError(t, err)
		require.NotEmpty(t, getParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("response-content-disposition"))
	})

	t.Run("OSS", func(t *testing.T) {
		policy := &ent.StoragePolicy{
			Type:       types.PolicyTypeOss,
			Server:     "https://oss-cn-hangzhou.aliyuncs.com",
			BucketName: "test-bucket",
			IsPrivate:  true,
			AccessKey:  "AKEXAMPLE",
			SecretKey:  "SKEXAMPLE",
			Settings: &types.PolicySetting{
				Region: "cn-hangzhou",
			},
		}
		h, err := oss.New(ctx, policy, nil, nil, l, nil)
		require.NoError(t, err)

		getPlain, err := h.Source(ctx, entity, plainArgs(http.MethodGet))
		require.NoError(t, err)
		headPlain, err := h.Source(ctx, entity, plainArgs(http.MethodHead))
		require.NoError(t, err)
		getPlainURL, err := url.Parse(getPlain)
		require.NoError(t, err)
		headPlainURL, err := url.Parse(headPlain)
		require.NoError(t, err)
		require.NotEmpty(t, headPlainURL.Query().Get("x-oss-signature"))
		require.NotEqual(t, getPlainURL.Query().Get("x-oss-signature"), headPlainURL.Query().Get("x-oss-signature"))

		getURL, err := h.Source(ctx, entity, downloadArgs(http.MethodGet))
		require.NoError(t, err)
		headURL, err := h.Source(ctx, entity, downloadArgs(http.MethodHead))
		require.NoError(t, err)
		getParsed, err := url.Parse(getURL)
		require.NoError(t, err)
		headParsed, err := url.Parse(headURL)
		require.NoError(t, err)
		require.NotEmpty(t, getParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("x-oss-traffic-limit"))
	})

	t.Run("COS", func(t *testing.T) {
		policy := &ent.StoragePolicy{
			Type:       types.PolicyTypeCos,
			Server:     "https://test-bucket-1250000000.cos.ap-guangzhou.myqcloud.com",
			BucketName: "test-bucket-1250000000",
			IsPrivate:  true,
			AccessKey:  "AKEXAMPLE",
			SecretKey:  "SKEXAMPLE",
			Settings:   &types.PolicySetting{},
		}
		h, err := cos.New(ctx, policy, nil, nil, l, nil)
		require.NoError(t, err)

		getPlain, err := h.Source(ctx, entity, plainArgs(http.MethodGet))
		require.NoError(t, err)
		headPlain, err := h.Source(ctx, entity, plainArgs(http.MethodHead))
		require.NoError(t, err)
		getPlainURL, err := url.Parse(getPlain)
		require.NoError(t, err)
		headPlainURL, err := url.Parse(headPlain)
		require.NoError(t, err)
		require.NotEmpty(t, headPlainURL.Query().Get("q-signature"))
		require.NotEqual(t, getPlainURL.Query().Get("q-signature"), headPlainURL.Query().Get("q-signature"))

		getURL, err := h.Source(ctx, entity, downloadArgs(http.MethodGet))
		require.NoError(t, err)
		headURL, err := h.Source(ctx, entity, downloadArgs(http.MethodHead))
		require.NoError(t, err)
		getParsed, err := url.Parse(getURL)
		require.NoError(t, err)
		headParsed, err := url.Parse(headURL)
		require.NoError(t, err)
		require.NotEmpty(t, getParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("x-cos-traffic-limit"))
	})

	t.Run("OBS", func(t *testing.T) {
		policy := &ent.StoragePolicy{
			Type:       types.PolicyTypeObs,
			Server:     "https://obs.cn-north-4.myhuaweicloud.com",
			BucketName: "test-bucket",
			IsPrivate:  true,
			AccessKey:  "AKEXAMPLE",
			SecretKey:  "SKEXAMPLE",
			Settings:   &types.PolicySetting{},
		}
		h, err := obs.New(ctx, policy, nil, nil, l, nil)
		require.NoError(t, err)

		getPlain, err := h.Source(ctx, entity, plainArgs(http.MethodGet))
		require.NoError(t, err)
		headPlain, err := h.Source(ctx, entity, plainArgs(http.MethodHead))
		require.NoError(t, err)
		getPlainURL, err := url.Parse(getPlain)
		require.NoError(t, err)
		headPlainURL, err := url.Parse(headPlain)
		require.NoError(t, err)
		require.NotEmpty(t, headPlainURL.Query().Get("Signature"))
		require.NotEqual(t, getPlainURL.Query().Get("Signature"), headPlainURL.Query().Get("Signature"))

		getURL, err := h.Source(ctx, entity, downloadArgs(http.MethodGet))
		require.NoError(t, err)
		headURL, err := h.Source(ctx, entity, downloadArgs(http.MethodHead))
		require.NoError(t, err)
		getParsed, err := url.Parse(getURL)
		require.NoError(t, err)
		headParsed, err := url.Parse(headURL)
		require.NoError(t, err)
		require.NotEmpty(t, getParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("x-obs-traffic-limit"))
	})

	t.Run("KS3", func(t *testing.T) {
		policy := &ent.StoragePolicy{
			Type:       types.PolicyTypeKs3,
			Server:     "https://ks3-cn-beijing.ksyuncs.com",
			BucketName: "test-bucket",
			IsPrivate:  true,
			AccessKey:  "AKEXAMPLE",
			SecretKey:  "SKEXAMPLE",
			Settings: &types.PolicySetting{
				Region: "BEIJING",
			},
		}
		h, err := ks3.New(ctx, policy, nil, nil, l, nil)
		require.NoError(t, err)

		getPlain, err := h.Source(ctx, entity, plainArgs(http.MethodGet))
		require.NoError(t, err)
		headPlain, err := h.Source(ctx, entity, plainArgs(http.MethodHead))
		require.NoError(t, err)
		getPlainURL, err := url.Parse(getPlain)
		require.NoError(t, err)
		headPlainURL, err := url.Parse(headPlain)
		require.NoError(t, err)
		require.NotEmpty(t, headPlainURL.Query().Get("Signature"))
		require.NotEqual(t, getPlainURL.Query().Get("Signature"), headPlainURL.Query().Get("Signature"))

		getURL, err := h.Source(ctx, entity, downloadArgs(http.MethodGet))
		require.NoError(t, err)
		headURL, err := h.Source(ctx, entity, downloadArgs(http.MethodHead))
		require.NoError(t, err)
		getParsed, err := url.Parse(getURL)
		require.NoError(t, err)
		headParsed, err := url.Parse(headURL)
		require.NoError(t, err)
		require.NotEmpty(t, getParsed.Query().Get("response-content-disposition"))
		require.Empty(t, headParsed.Query().Get("response-content-disposition"))
	})
}
