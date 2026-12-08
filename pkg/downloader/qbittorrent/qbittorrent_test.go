package qbittorrent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/request"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

type testConfigProvider struct {
	conf.ConfigProvider
}

func (testConfigProvider) System() *conf.System {
	return &conf.System{Mode: conf.MasterMode}
}

type testSettingProvider struct {
	setting.Provider
	tempPath string
}

func (s testSettingProvider) TempPath(context.Context) string {
	return s.tempPath
}

func newTestClient(t *testing.T, serverURL string) downloader.Downloader {
	t.Helper()
	client, err := NewClient(
		logging.NewConsoleLogger(logging.LevelError),
		request.NewClient(testConfigProvider{}),
		testSettingProvider{tempPath: t.TempDir()},
		&types.QBittorrentSetting{
			Server:   serverURL,
			User:     "admin",
			Password: "secret",
			TempPath: t.TempDir(),
		},
	)
	require.NoError(t, err)
	return client
}

func TestLoginCompatibility(t *testing.T) {
	t.Run("legacy 200 Ok login with SID cookie", func(t *testing.T) {
		var loginCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				loginCalls.Add(1)
				require.NoError(t, r.ParseForm())
				require.Equal(t, "admin", r.FormValue("username"))
				require.Equal(t, "secret", r.FormValue("password"))
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "legacy-token", Path: "/"})
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("Ok."))
			case "/api/v2/app/version":
				c, err := r.Cookie("SID")
				if err != nil || c.Value != "legacy-token" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("v5.1.4"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		version, err := dl.Test(context.Background())
		require.NoError(t, err)
		require.Equal(t, "v5.1.4", version)
		require.Equal(t, int32(1), loginCalls.Load())
	})

	t.Run("qBittorrent 5.2+ 204 login with QBT_SID cookie", func(t *testing.T) {
		var loginCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				loginCalls.Add(1)
				http.SetCookie(w, &http.Cookie{
					Name:     "QBT_SID_8080",
					Value:    "v52-token",
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteLaxMode,
				})
				w.WriteHeader(http.StatusNoContent)
			case "/api/v2/app/version":
				c, err := r.Cookie("QBT_SID_8080")
				if err != nil || c.Value != "v52-token" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("v5.2.4"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		version, err := dl.Test(context.Background())
		require.NoError(t, err)
		require.Equal(t, "v5.2.4", version)
		require.Equal(t, int32(1), loginCalls.Load())
	})

	t.Run("invalid credentials 200 Fails and 401 Unauthorized", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{name: "legacy Fails.", status: http.StatusOK, body: "Fails."},
			{name: "5.2+ 401", status: http.StatusUnauthorized, body: "Unauthorized"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v2/auth/login" {
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(tc.body))
						return
					}
					w.WriteHeader(http.StatusForbidden)
				}))
				defer srv.Close()

				dl := newTestClient(t, srv.URL)
				_, err := dl.Test(context.Background())
				require.Error(t, err)
			})
		}
	})

	t.Run("persistent 403 does not recurse infinitely", func(t *testing.T) {
		var loginCalls, versionCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/auth/login":
				loginCalls.Add(1)
				w.WriteHeader(http.StatusNoContent)
			case "/api/v2/app/version":
				versionCalls.Add(1)
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("Forbidden"))
			}
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		_, err := dl.Test(context.Background())
		require.Error(t, err)
		require.Equal(t, int32(1), loginCalls.Load())
		require.Equal(t, int32(2), versionCalls.Load())
	})
}

func TestCreateTaskCompatibility(t *testing.T) {
	const magnet = "magnet:?xt=urn:btih:66efe1be0eb8f73fe1222c60694308cfcfb28a74"
	const hash = "66efe1be0eb8f73fe1222c60694308cfcfb28a74"

	t.Run("legacy 200 Ok.", func(t *testing.T) {
		var gotURL, gotTag string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/api/v2/torrents/add", r.URL.Path)
			require.NoError(t, r.ParseMultipartForm(1<<20))
			gotURL = r.FormValue("urls")
			gotTag = r.FormValue("tags")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		handle, err := dl.CreateTask(context.Background(), magnet, nil)
		require.NoError(t, err)
		require.NotEmpty(t, handle.ID)
		require.Empty(t, handle.Hash)
		require.Equal(t, magnet, gotURL)
		require.Equal(t, crTagPrefix+handle.ID, gotTag)
	})

	t.Run("5.2+ 200 JSON sets Hash from added_torrent_ids", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/api/v2/torrents/add", r.URL.Path)
			require.NoError(t, r.ParseMultipartForm(1<<20))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(addTorrentResponse{
				SuccessCount:    1,
				FailureCount:    0,
				PendingCount:    0,
				AddedTorrentIDs: []string{hash},
			})
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		handle, err := dl.CreateTask(context.Background(), magnet, nil)
		require.NoError(t, err)
		require.NotEmpty(t, handle.ID)
		require.Equal(t, hash, handle.Hash)
	})

	t.Run("5.2+ 202 Accepted JSON for async torrent URL", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/api/v2/torrents/add", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(addTorrentResponse{
				SuccessCount:    0,
				FailureCount:    0,
				PendingCount:    1,
				AddedTorrentIDs: []string{},
			})
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		handle, err := dl.CreateTask(context.Background(), "https://example.com/file.torrent", nil)
		require.NoError(t, err)
		require.NotEmpty(t, handle.ID)
		require.Empty(t, handle.Hash)
	})

	t.Run("failure and conflict responses return error", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{name: "5.2+ 409 Conflict", status: http.StatusConflict, body: "Conflict"},
			{name: "legacy 200 Fails.", status: http.StatusOK, body: "Fails."},
			{name: "5.2+ JSON zero success", status: http.StatusOK, body: `{"added_torrent_ids":[],"failure_count":1,"pending_count":0,"success_count":0}`},
			{name: "415 invalid torrent", status: http.StatusUnsupportedMediaType, body: ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				dl := newTestClient(t, srv.URL)
				handle, err := dl.CreateTask(context.Background(), magnet, nil)
				require.Nil(t, handle)
				require.Error(t, err)
			})
		}
	})
}

func TestCancelResolvesEmptyHashByTag(t *testing.T) {
	t.Run("resolves hash via torrents/info when handle.Hash is empty", func(t *testing.T) {
		var deletedHashes, deletedTags string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, r.ParseMultipartForm(1<<20))
			switch r.URL.Path {
			case "/api/v2/torrents/info":
				require.Equal(t, "cr-task-1", r.FormValue("tag"))
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]Torrent{{Hash: "hash-abc"}})
			case "/api/v2/torrents/delete":
				deletedHashes = r.FormValue("hashes")
				require.Equal(t, "true", r.FormValue("deleteFiles"))
				w.WriteHeader(http.StatusNoContent)
			case "/api/v2/torrents/deleteTags":
				deletedTags = r.FormValue("tags")
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		err := dl.Cancel(context.Background(), &downloader.TaskHandle{ID: "task-1"})
		require.NoError(t, err)
		require.Equal(t, "hash-abc", deletedHashes)
		require.Equal(t, "cr-task-1", deletedTags)
	})

	t.Run("skips torrents/delete when no torrent matches tag", func(t *testing.T) {
		var deleteCalled, deleteTagsCalled bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, r.ParseMultipartForm(1<<20))
			switch r.URL.Path {
			case "/api/v2/torrents/info":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("[]"))
			case "/api/v2/torrents/delete":
				deleteCalled = true
				w.WriteHeader(http.StatusOK)
			case "/api/v2/torrents/deleteTags":
				deleteTagsCalled = true
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		dl := newTestClient(t, srv.URL)
		err := dl.Cancel(context.Background(), &downloader.TaskHandle{ID: "task-2"})
		require.NoError(t, err)
		require.False(t, deleteCalled)
		require.True(t, deleteTagsCalled)
	})
}

func TestInfoStoppedDLState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseMultipartForm(1<<20))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]Torrent{{
				Hash:     "hash-123",
				Name:     "ubuntu.iso",
				State:    "stoppedDL",
				SavePath: "/downloads/task-1",
				Size:     100,
			}})
		case "/api/v2/torrents/files":
			_ = json.NewEncoder(w).Encode([]File{{Index: 0, Name: "ubuntu.iso", Size: 100, Priority: 1}})
		case "/api/v2/torrents/pieceStates":
			_ = json.NewEncoder(w).Encode([]int{2, 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dl := newTestClient(t, srv.URL)
	status, err := dl.Info(context.Background(), &downloader.TaskHandle{ID: "task-1"})
	require.NoError(t, err)
	require.Equal(t, downloader.StatusDownloading, status.State)
	require.Equal(t, "hash-123", status.Hash)
}
