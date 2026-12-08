package dbfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/entity"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/metadata"
	_ "github.com/cloudreve/Cloudreve/v4/ent/runtime"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/conf"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

func TestDeleteFilesBottomUpBoundedAndResumable(t *testing.T) {
	origBatch, origDirBatch := deleteBatchSize, deleteDirBatchSize
	deleteBatchSize = 3
	deleteDirBatchSize = 2
	t.Cleanup(func() {
		deleteBatchSize = origBatch
		deleteDirBatchSize = origDirBatch
	})

	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "bottomup.db")+"?_fk=1")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx))

	grp, err := client.Group.Create().SetName("user").SetPermissions(&boolset.BooleanSet{}).Save(ctx)
	require.NoError(t, err)
	owner, err := client.User.Create().SetEmail("owner@example.com").SetNick("owner").SetGroupID(grp.ID).Save(ctx)
	require.NoError(t, err)
	owner.SetGroup(grp)
	policy, err := client.StoragePolicy.Create().
		SetName("local").
		SetType(string(types.PolicyTypeLocal)).
		SetDirNameRule("uploads").
		SetFileNameRule("{originname}").
		SetSettings(&types.PolicySetting{}).
		Save(ctx)
	require.NoError(t, err)

	// Build a 3-level recycle-bin tree with 6 directories, 15 files, and 1 symbolic folder.
	trashRoot, err := client.File.Create().
		SetName("trash-root").
		SetOwnerID(owner.ID).
		SetType(int(types.FileTypeFolder)).
		Save(ctx)
	require.NoError(t, err)
	_, err = client.Metadata.Create().
		SetFile(trashRoot).
		SetName(MetadataExpectedCollectTime).
		SetValue("100").
		SetIsPublic(true).
		Save(ctx)
	require.NoError(t, err)

	parentOf := map[int]int{}
	totalSize := int64(0)
	addFile := func(parent *ent.File, name string, size int64) *ent.File {
		e, err := client.Entity.Create().
			SetType(int(types.EntityTypeVersion)).
			SetSource(name).
			SetSize(size).
			SetReferenceCount(1).
			SetStoragePolicyID(policy.ID).
			SetUserID(owner.ID).
			Save(ctx)
		require.NoError(t, err)
		f, err := client.File.Create().
			SetName(name).
			SetOwnerID(owner.ID).
			SetParent(parent).
			SetType(int(types.FileTypeFile)).
			SetSize(size).
			AddEntities(e).
			Save(ctx)
		require.NoError(t, err)
		parentOf[f.ID] = parent.ID
		totalSize += size
		return f
	}

	for i := 0; i < 3; i++ {
		sub, err := client.File.Create().
			SetName(fmt.Sprintf("sub-%d", i)).
			SetOwnerID(owner.ID).
			SetParent(trashRoot).
			SetType(int(types.FileTypeFolder)).
			Save(ctx)
		require.NoError(t, err)
		parentOf[sub.ID] = trashRoot.ID
		for j := 0; j < 2; j++ {
			addFile(sub, fmt.Sprintf("f-%d-%d", i, j), 10)
		}
		deep, err := client.File.Create().
			SetName(fmt.Sprintf("deep-%d", i)).
			SetOwnerID(owner.ID).
			SetParent(sub).
			SetType(int(types.FileTypeFolder)).
			Save(ctx)
		require.NoError(t, err)
		parentOf[deep.ID] = sub.ID
		for j := 0; j < 3; j++ {
			addFile(deep, fmt.Sprintf("df-%d-%d", i, j), 20)
		}
	}

	// Symbolic folder under trashRoot with a child record that must NOT be traversed.
	symFolder, err := client.File.Create().
		SetName("sym").
		SetOwnerID(owner.ID).
		SetParent(trashRoot).
		SetType(int(types.FileTypeFolder)).
		SetIsSymbolic(true).
		Save(ctx)
	require.NoError(t, err)
	parentOf[symFolder.ID] = trashRoot.ID

	err = client.User.UpdateOneID(owner.ID).SetStorage(totalSize).Exec(ctx)
	require.NoError(t, err)

	d := &DBFS{
		user:       owner,
		fileClient: inventory.NewFileClient(client, conf.SQLiteDB, nil),
		userClient: inventory.NewUserClient(client),
		l:          logging.NewConsoleLogger(logging.LevelError),
	}

	target := newFile(nil, trashRoot)
	target.OwnerModel = owner
	t.Cleanup(target.Recycle)

	// Interrupt after 2 committed batches to verify crash-safety and resumability.
	deletedBatchOf := map[int]int{}
	batchNum := 0
	var allStaleIDs []int
	interruptErr := errors.New("simulated interrupt")

	_, _, err = d.deleteFiles(ctx, []*File{target}, nil, func(_ context.Context, staleEntityIDs, deletedFileIDs []int) error {
		batchNum++
		require.LessOrEqual(t, len(deletedFileIDs), deleteBatchSize)
		for _, fid := range deletedFileIDs {
			deletedBatchOf[fid] = batchNum
		}
		allStaleIDs = append(allStaleIDs, staleEntityIDs...)
		if batchNum == 2 {
			return interruptErr
		}
		return nil
	})
	require.ErrorIs(t, err, interruptErr)

	// After interruption: trashRoot MUST still exist with its expire metadata,
	// and NO remaining descendants may have been orphaned (file_children IS NULL).
	exists, err := client.File.Query().Where(file.ID(trashRoot.ID)).Exist(ctx)
	require.NoError(t, err)
	require.True(t, exists, "trash root must remain intact until its subtree is empty")

	metaExists, err := client.Metadata.Query().
		Where(metadata.FileID(trashRoot.ID), metadata.Name(MetadataExpectedCollectTime)).
		Exist(ctx)
	require.NoError(t, err)
	require.True(t, metaExists)

	orphans, err := client.File.Query().
		Where(file.Not(file.HasParent()), file.IDNEQ(trashRoot.ID)).
		Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, orphans, "interrupted bottom-up delete must not create top-level orphan files")

	// Resume deletion from the same trash root to completion.
	_, _, err = d.deleteFiles(ctx, []*File{target}, nil, func(_ context.Context, staleEntityIDs, deletedFileIDs []int) error {
		batchNum++
		require.LessOrEqual(t, len(deletedFileIDs), deleteBatchSize)
		for _, fid := range deletedFileIDs {
			deletedBatchOf[fid] = batchNum
		}
		allStaleIDs = append(allStaleIDs, staleEntityIDs...)
		return nil
	})
	require.NoError(t, err)

	// Every child must have been deleted in an earlier or the same batch as its parent.
	for childID, parentID := range parentOf {
		cb, okC := deletedBatchOf[childID]
		pb, okP := deletedBatchOf[parentID]
		require.True(t, okC, "child %d should have been deleted", childID)
		require.True(t, okP, "parent %d should have been deleted", parentID)
		require.LessOrEqual(t, cb, pb, "child %d (batch %d) deleted after parent %d (batch %d)", childID, cb, parentID, pb)
	}

	remainingFiles, err := client.File.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, remainingFiles)

	staleCount, err := client.Entity.Query().Where(entity.ReferenceCountLTE(0)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 15, staleCount)
	require.Len(t, allStaleIDs, 15)

	updatedUser, err := client.User.Get(ctx, owner.ID)
	require.NoError(t, err)
	require.Equal(t, int64(0), updatedUser.Storage)
}

func TestDeleteFilesFallbackAndNestedTargets(t *testing.T) {
	origBatch, origDirBatch := deleteBatchSize, deleteDirBatchSize
	deleteBatchSize = 2
	deleteDirBatchSize = 2
	t.Cleanup(func() {
		deleteBatchSize = origBatch
		deleteDirBatchSize = origDirBatch
	})

	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "fallback.db")+"?_fk=1")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db)))
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	ctx := context.Background()
	require.NoError(t, client.Schema.Create(ctx))

	grp, err := client.Group.Create().SetName("user").SetPermissions(&boolset.BooleanSet{}).Save(ctx)
	require.NoError(t, err)
	owner, err := client.User.Create().SetEmail("owner@example.com").SetNick("owner").SetGroupID(grp.ID).Save(ctx)
	require.NoError(t, err)
	owner.SetGroup(grp)
	policy, err := client.StoragePolicy.Create().
		SetName("local").
		SetType(string(types.PolicyTypeLocal)).
		SetDirNameRule("uploads").
		SetFileNameRule("{originname}").
		SetSettings(&types.PolicySetting{}).
		Save(ctx)
	require.NoError(t, err)

	parent, err := client.File.Create().SetName("parent").SetOwnerID(owner.ID).SetType(int(types.FileTypeFolder)).Save(ctx)
	require.NoError(t, err)
	childDir, err := client.File.Create().SetName("childDir").SetOwnerID(owner.ID).SetParent(parent).SetType(int(types.FileTypeFolder)).Save(ctx)
	require.NoError(t, err)
	e1, err := client.Entity.Create().SetType(int(types.EntityTypeVersion)).SetSource("a").SetSize(100).SetReferenceCount(1).SetStoragePolicyID(policy.ID).SetUserID(owner.ID).Save(ctx)
	require.NoError(t, err)
	_, err = client.File.Create().SetName("a.txt").SetOwnerID(owner.ID).SetParent(childDir).SetType(int(types.FileTypeFile)).SetSize(100).AddEntities(e1).Save(ctx)
	require.NoError(t, err)
	require.NoError(t, client.User.UpdateOneID(owner.ID).SetStorage(100).Exec(ctx))

	d := &DBFS{
		user:       owner,
		fileClient: inventory.NewFileClient(client, conf.SQLiteDB, nil),
		userClient: inventory.NewUserClient(client),
		l:          logging.NewConsoleLogger(logging.LevelError),
	}

	tParent := newFile(nil, parent)
	tParent.OwnerModel = owner
	tChild := newFile(tParent, childDir)
	t.Cleanup(tParent.Recycle)

	// Pass both nested childDir and parent with onBatch == nil (fallback path).
	staleEntities, deletedIDs, err := d.deleteFiles(ctx, []*File{tChild, tParent}, nil, nil)
	require.NoError(t, err)
	require.Len(t, staleEntities, 1)
	require.Equal(t, e1.ID, staleEntities[0].ID())
	require.GreaterOrEqual(t, len(deletedIDs), 3)

	remaining, err := client.File.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, remaining)

	u, err := client.User.Get(ctx, owner.ID)
	require.NoError(t, err)
	require.Equal(t, int64(0), u.Storage)
}
