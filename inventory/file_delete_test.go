package inventory

import (
	"context"
	stdsql "database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/directlink"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/metadata"
	_ "github.com/cloudreve/Cloudreve/v4/ent/runtime"
	"github.com/cloudreve/Cloudreve/v4/ent/share"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/stretchr/testify/require"
)

func newFileDeleteTestClient(t *testing.T) (*ent.Client, FileClient, *ent.User, *ent.StoragePolicy) {
	t.Helper()
	db, err := stdsql.Open("sqlite3", filepath.Join(t.TempDir(), "delete.db")+"?_fk=1")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx))

	grp, err := client.Group.Create().SetName("user").SetPermissions(&boolset.BooleanSet{}).Save(ctx)
	require.NoError(t, err)
	u, err := client.User.Create().SetEmail("u@example.com").SetNick("u").SetGroupID(grp.ID).Save(ctx)
	require.NoError(t, err)
	policy, err := client.StoragePolicy.Create().
		SetName("local").
		SetType(string(types.PolicyTypeLocal)).
		SetDirNameRule("uploads").
		SetFileNameRule("{originname}").
		SetSettings(&types.PolicySetting{}).
		Save(ctx)
	require.NoError(t, err)

	return client, NewFileClient(client, conf.SQLiteDB, nil), u, policy
}

func TestListChildrenForDeletePagination(t *testing.T) {
	client, fc, u, _ := newFileDeleteTestClient(t)
	ctx := context.Background()

	p1, err := client.File.Create().SetName("p1").SetOwnerID(u.ID).SetType(int(types.FileTypeFolder)).Save(ctx)
	require.NoError(t, err)
	p2, err := client.File.Create().SetName("p2").SetOwnerID(u.ID).SetType(int(types.FileTypeFolder)).Save(ctx)
	require.NoError(t, err)

	var expected []int
	for i := 0; i < 5; i++ {
		parent := p1
		if i%2 == 1 {
			parent = p2
		}
		f, err := client.File.Create().
			SetName(fmt.Sprintf("f-%d", i)).
			SetOwnerID(u.ID).
			SetParent(parent).
			SetType(int(types.FileTypeFile)).
			Save(ctx)
		require.NoError(t, err)
		expected = append(expected, f.ID)
	}

	var got []int
	afterID := 0
	for {
		batch, err := fc.ListChildrenForDelete(ctx, []int{p1.ID, p2.ID}, afterID, 2)
		require.NoError(t, err)
		require.LessOrEqual(t, len(batch), 2)
		for _, n := range batch {
			got = append(got, n.ID)
			require.Equal(t, u.ID, n.OwnerID)
		}
		if len(batch) < 2 {
			break
		}
		afterID = batch[len(batch)-1].ID
	}

	require.Equal(t, expected, got)
}

func TestDeleteNodesRefCountStorageDiffAndCleanup(t *testing.T) {
	client, fc, u, policy := newFileDeleteTestClient(t)
	ctx := context.Background()

	root, err := client.File.Create().SetName(RootFolderName).SetOwnerID(u.ID).SetType(int(types.FileTypeFolder)).Save(ctx)
	require.NoError(t, err)

	sharedEnt, err := client.Entity.Create().
		SetType(int(types.EntityTypeVersion)).
		SetSource("shared.bin").
		SetSize(100).
		SetReferenceCount(2).
		SetStoragePolicyID(policy.ID).
		SetUserID(u.ID).
		Save(ctx)
	require.NoError(t, err)

	uniqueEnt, err := client.Entity.Create().
		SetType(int(types.EntityTypeVersion)).
		SetSource("unique.bin").
		SetSize(250).
		SetReferenceCount(1).
		SetStoragePolicyID(policy.ID).
		SetUserID(u.ID).
		Save(ctx)
	require.NoError(t, err)

	unlinkEnt, err := client.Entity.Create().
		SetType(int(types.EntityTypeVersion)).
		SetSource("unlink.bin").
		SetSize(50).
		SetReferenceCount(1).
		SetStoragePolicyID(policy.ID).
		SetUserID(u.ID).
		Save(ctx)
	require.NoError(t, err)

	fKeep, err := client.File.Create().
		SetName("keep.bin").
		SetOwnerID(u.ID).
		SetParent(root).
		SetType(int(types.FileTypeFile)).
		SetSize(100).
		AddEntities(sharedEnt).
		Save(ctx)
	require.NoError(t, err)

	fDel, err := client.File.Create().
		SetName("del.bin").
		SetOwnerID(u.ID).
		SetParent(root).
		SetType(int(types.FileTypeFile)).
		SetSize(350).
		AddEntities(sharedEnt, uniqueEnt).
		Save(ctx)
	require.NoError(t, err)

	fUnlink, err := client.File.Create().
		SetName("unlink.bin").
		SetOwnerID(u.ID).
		SetParent(root).
		SetType(int(types.FileTypeFile)).
		SetSize(50).
		AddEntities(unlinkEnt).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Metadata.Create().SetFile(fDel).SetName("k").SetValue("v").SetIsPublic(true).Save(ctx)
	require.NoError(t, err)
	_, err = client.DirectLink.Create().SetFile(fDel).SetName("dl").SetDownloads(0).SetSpeed(0).Save(ctx)
	require.NoError(t, err)
	_, err = client.Share.Create().SetFile(fDel).SetUser(u).Save(ctx)
	require.NoError(t, err)

	// Pass duplicate node to confirm deduplication does not double-decrement.
	staleIDs, diff, err := fc.DeleteNodes(ctx, []FileDeleteNode{
		{ID: fDel.ID, OwnerID: u.ID, Type: int(types.FileTypeFile)},
		{ID: fDel.ID, OwnerID: u.ID, Type: int(types.FileTypeFile)},
	}, nil)
	require.NoError(t, err)
	require.Equal(t, []int{uniqueEnt.ID}, staleIDs)
	require.Equal(t, int64(-350), diff[u.ID])

	// Shared entity refcount decremented to 1 (not orphaned).
	gotShared, err := client.Entity.Get(ctx, sharedEnt.ID)
	require.NoError(t, err)
	require.Equal(t, 1, gotShared.ReferenceCount)

	// Unique entity refcount is 0 and Props remains nil when options == nil.
	gotUnique, err := client.Entity.Get(ctx, uniqueEnt.ID)
	require.NoError(t, err)
	require.Equal(t, 0, gotUnique.ReferenceCount)
	require.Nil(t, gotUnique.Props)

	// Related metadata, direct link, share, and file row are deleted; surviving file remains.
	cnt, err := client.File.Query().Where(file.ID(fDel.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, cnt)
	cnt, err = client.File.Query().Where(file.ID(fKeep.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, cnt)
	cnt, err = client.Metadata.Query().Where(metadata.FileID(fDel.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, cnt)
	cnt, err = client.DirectLink.Query().Where(directlink.FileID(fDel.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, cnt)
	cnt, err = client.Share.Query().Where(share.HasFileWith(file.ID(fDel.ID))).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, cnt)

	// UnlinkOnly option sets recycle_options on newly orphaned entity.
	staleIDs, diff, err = fc.DeleteNodes(ctx, []FileDeleteNode{
		{ID: fUnlink.ID, OwnerID: u.ID, Type: int(types.FileTypeFile)},
	}, &types.EntityProps{UnlinkOnly: true})
	require.NoError(t, err)
	require.Equal(t, []int{unlinkEnt.ID}, staleIDs)
	require.Equal(t, int64(-50), diff[u.ID])

	gotUnlink, err := client.Entity.Get(ctx, unlinkEnt.ID)
	require.NoError(t, err)
	require.NotNil(t, gotUnlink.Props)
	require.True(t, gotUnlink.Props.UnlinkOnly)

	// ListStaleEntitiesBatch paginates only reference_count <= 0 entities in ID order.
	var streamed []int
	afterID := 0
	for {
		batch, err := fc.ListStaleEntitiesBatch(ctx, afterID, 1)
		require.NoError(t, err)
		if len(batch) == 0 {
			break
		}
		require.Len(t, batch, 1)
		streamed = append(streamed, batch[0].ID)
		afterID = batch[0].ID
	}
	require.Equal(t, []int{uniqueEnt.ID, unlinkEnt.ID}, streamed)
	// Confirm shared entity was not included.
	staleCount, err := client.Entity.Query().Where(entity.ReferenceCountLTE(0)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, staleCount)
}
