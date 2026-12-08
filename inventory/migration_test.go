package inventory

import (
	"context"
	stdsql "database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	_ "github.com/cloudreve/Cloudreve/v4/ent/runtime"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/stretchr/testify/require"
)

func TestMigrateDefaultModel3DViewerIdempotent(t *testing.T) {
	db, err := stdsql.Open("sqlite3", filepath.Join(t.TempDir(), "migration.db"))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx))

	initialIcons, err := json.Marshal([]types.FileTypeIconSetting{
		{Exts: []string{"pdf"}, Color: "#f44336", Icon: "pdf"},
	})
	require.NoError(t, err)
	initialViewers, err := json.Marshal([]types.ViewerGroup{
		{Viewers: []types.Viewer{{ID: "pdf", Type: types.ViewerTypeBuiltin, Exts: []string{"pdf"}}}},
	})
	require.NoError(t, err)

	_, err = client.Setting.Create().SetName("explorer_icons").SetValue(string(initialIcons)).Save(ctx)
	require.NoError(t, err)
	_, err = client.Setting.Create().SetName("file_viewers").SetValue(string(initialViewers)).Save(ctx)
	require.NoError(t, err)

	require.NoError(t, migrateDefaultModel3DViewer(client, ctx))
	// Second run must be idempotent without duplicating entries.
	require.NoError(t, migrateDefaultModel3DViewer(client, ctx))

	iconRow, err := client.Setting.Query().Where(setting.Name("explorer_icons")).Only(ctx)
	require.NoError(t, err)
	var icons []types.FileTypeIconSetting
	require.NoError(t, json.Unmarshal([]byte(iconRow.Value), &icons))
	require.Len(t, icons, 2)
	require.Equal(t, "model3d", icons[1].Icon)
	require.Contains(t, icons[1].Exts, "glb")
	require.Contains(t, icons[1].Exts, "fbx")

	viewerRow, err := client.Setting.Query().Where(setting.Name("file_viewers")).Only(ctx)
	require.NoError(t, err)
	var groups []types.ViewerGroup
	require.NoError(t, json.Unmarshal([]byte(viewerRow.Value), &groups))
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Viewers, 2)
	require.Equal(t, "model3d", groups[0].Viewers[1].ID)
	require.Equal(t, types.ViewerType(types.ViewerTypeBuiltin), groups[0].Viewers[1].Type)
	require.Equal(t, []string{"glb", "gltf", "fbx", "obj", "stl", "ply"}, groups[0].Viewers[1].Exts)
}
