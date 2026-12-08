package entitysource

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/driver"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/encrypt"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/request"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

type stubEntity struct {
	id        int
	size      int64
	source    string
	props     *types.EntityProps
	encrypted bool
}

func (e *stubEntity) ID() int                       { return e.id }
func (e *stubEntity) Type() types.EntityType        { return types.EntityTypeVersion }
func (e *stubEntity) Size() int64                   { return e.size }
func (e *stubEntity) UpdatedAt() time.Time          { return time.Now() }
func (e *stubEntity) CreatedAt() time.Time          { return time.Now() }
func (e *stubEntity) Source() string                { return e.source }
func (e *stubEntity) ReferenceCount() int           { return 1 }
func (e *stubEntity) PolicyID() int                 { return 1 }
func (e *stubEntity) UploadSessionID() *uuid.UUID   { return nil }
func (e *stubEntity) CreatedBy() *ent.User          { return nil }
func (e *stubEntity) Model() *ent.Entity            { return nil }
func (e *stubEntity) Props() *types.EntityProps     { return e.props }
func (e *stubEntity) Encrypted() bool               { return e.encrypted }

type stubRemoteHandler struct {
	driver.Handler
	upstreamURL string
	lastArgs    *driver.GetSourceArgs
}

func (h *stubRemoteHandler) Capabilities() *driver.Capabilities {
	return &driver.Capabilities{
		StaticFeatures: &boolset.BooleanSet{},
	}
}

func (h *stubRemoteHandler) Source(_ context.Context, e fs.Entity, args *driver.GetSourceArgs) (string, error) {
	copied := *args
	h.lastArgs = &copied

	u, err := url.Parse(h.upstreamURL)
	if err != nil {
		return "", err
	}
	u.Path = "/" + strings.TrimPrefix(e.Source(), "/")
	q := u.Query()
	q.Set("signed_method", args.HTTPMethod())
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func newMethodValidatingUpstream(t *testing.T, payload string) (*httptest.Server, *[]string) {
	t.Helper()
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		signedMethod := r.URL.Query().Get("signed_method")
		if r.Method != signedMethod {
			http.Error(w, "SignatureDoesNotMatch", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, payload)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &methods
}

type stubConfigProvider struct {
	conf.ConfigProvider
}

func (stubConfigProvider) System() *conf.System {
	return &conf.System{Mode: conf.MasterMode}
}

func newTestEntitySource(t *testing.T, h driver.Handler, e fs.Entity, cryptorFactory encrypt.CryptorFactory) EntitySource {
	t.Helper()
	hasher, err := hashid.New("test-salt")
	require.NoError(t, err)
	policy := &ent.StoragePolicy{
		ID:       1,
		Type:     types.PolicyTypeS3,
		Settings: &types.PolicySetting{},
	}
	l := logging.NewConsoleLogger(logging.LevelError)
	cfg := stubConfigProvider{}
	return NewEntitySource(
		e,
		h,
		policy,
		nil,
		nil,
		hasher,
		request.NewClient(cfg, request.WithLogger(l)),
		l,
		cfg,
		nil,
		cryptorFactory,
		WithContext(context.Background()),
	)
}

func TestServeRemoteMethods(t *testing.T) {
	t.Run("HEAD non-empty file signs HEAD and returns headers without body", func(t *testing.T) {
		const content = "<tvshow><title>Example</title></tvshow>"
		upstream, methods := newMethodValidatingUpstream(t, content)
		handler := &stubRemoteHandler{upstreamURL: upstream.URL}
		es := newTestEntitySource(t, handler, &stubEntity{id: 42, size: int64(len(content)), source: "tvshow.nfo"}, nil)

		req := httptest.NewRequest(http.MethodHead, "/dav/tvshow.nfo", nil)
		rec := httptest.NewRecorder()
		es.Serve(rec, req)

		res := rec.Result()
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)

		require.Equal(t, http.StatusOK, res.StatusCode)
		require.Equal(t, strconv.Itoa(len(content)), res.Header.Get("Content-Length"))
		require.Equal(t, "application/xml", res.Header.Get("Content-Type"))
		require.NotEmpty(t, res.Header.Get("Etag"))
		require.Empty(t, body)
		require.Equal(t, []string{http.MethodHead}, *methods)
		require.NotNil(t, handler.lastArgs)
		require.Equal(t, http.MethodHead, handler.lastArgs.Method)
	})

	t.Run("HEAD empty file returns 200 with zero content length", func(t *testing.T) {
		upstream, methods := newMethodValidatingUpstream(t, "")
		handler := &stubRemoteHandler{upstreamURL: upstream.URL}
		es := newTestEntitySource(t, handler, &stubEntity{id: 43, size: 0, source: "empty.nfo"}, nil)

		req := httptest.NewRequest(http.MethodHead, "/dav/empty.nfo", nil)
		rec := httptest.NewRecorder()
		es.Serve(rec, req)

		res := rec.Result()
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)

		require.Equal(t, http.StatusOK, res.StatusCode)
		require.Equal(t, "0", res.Header.Get("Content-Length"))
		require.Empty(t, body)
		require.Equal(t, []string{http.MethodHead}, *methods)
	})

	t.Run("HEAD encrypted file skips decryptor initialization", func(t *testing.T) {
		const content = "encrypted-bytes"
		upstream, methods := newMethodValidatingUpstream(t, content)
		handler := &stubRemoteHandler{upstreamURL: upstream.URL}
		cryptorCalled := false
		cryptorFactory := func(types.Cipher) (encrypt.Cryptor, error) {
			cryptorCalled = true
			return nil, nil
		}
		entity := &stubEntity{
			id:        44,
			size:      int64(len(content)),
			source:    "secret.nfo",
			encrypted: true,
			props: &types.EntityProps{
				EncryptMetadata: &types.EncryptMetadata{
					Algorithm: types.CipherAES256CTR,
				},
			},
		}
		es := newTestEntitySource(t, handler, entity, cryptorFactory)

		req := httptest.NewRequest(http.MethodHead, "/dav/secret.nfo", nil)
		rec := httptest.NewRecorder()
		es.Serve(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, cryptorCalled)
		require.Equal(t, []string{http.MethodHead}, *methods)
	})

	t.Run("GET signs GET and returns full body", func(t *testing.T) {
		const content = "hello world"
		upstream, methods := newMethodValidatingUpstream(t, content)
		handler := &stubRemoteHandler{upstreamURL: upstream.URL}
		es := newTestEntitySource(t, handler, &stubEntity{id: 45, size: int64(len(content)), source: "hello.txt"}, nil)

		req := httptest.NewRequest(http.MethodGet, "/dav/hello.txt", nil)
		rec := httptest.NewRecorder()
		es.Serve(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, content, rec.Body.String())
		require.Equal(t, []string{http.MethodGet}, *methods)
	})

	t.Run("POST normalizes upstream method to GET", func(t *testing.T) {
		const content = "post-read"
		upstream, methods := newMethodValidatingUpstream(t, content)
		handler := &stubRemoteHandler{upstreamURL: upstream.URL}
		es := newTestEntitySource(t, handler, &stubEntity{id: 46, size: int64(len(content)), source: "post.txt"}, nil)

		req := httptest.NewRequest(http.MethodPost, "/dav/post.txt", strings.NewReader("ignored"))
		rec := httptest.NewRecorder()
		es.Serve(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, content, rec.Body.String())
		require.Equal(t, []string{http.MethodGet}, *methods)
	})
}

func TestUrlAndReadMethodHandling(t *testing.T) {
	const content = "file-data"
	upstream, methods := newMethodValidatingUpstream(t, content)
	handler := &stubRemoteHandler{upstreamURL: upstream.URL}
	es := newTestEntitySource(t, handler, &stubEntity{id: 47, size: int64(len(content)), source: "data.bin"}, nil)

	// Explicit HEAD URL generation
	headURL, err := es.Url(context.Background(), WithNoInternalProxy(), WithMethod(http.MethodHead))
	require.NoError(t, err)
	parsed, err := url.Parse(headURL.Url)
	require.NoError(t, err)
	require.Equal(t, http.MethodHead, parsed.Query().Get("signed_method"))

	// Subsequent Read must force GET rather than reusing HEAD option
	defer es.Close()
	got, err := io.ReadAll(es)
	require.NoError(t, err)
	require.Equal(t, content, string(got))
	require.Equal(t, []string{http.MethodGet}, *methods)
}
