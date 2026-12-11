package explorer

import (
	"context"
	"net/url"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/boolset"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

type stubShareTestSettings struct {
	setting.Provider
}

func (stubShareTestSettings) ExposeUserEmail(context.Context) bool {
	return false
}

type stubShareTestDep struct {
	dependency.Dep
}

func (stubShareTestDep) SettingProvider() setting.Provider {
	return stubShareTestSettings{}
}

func TestBuildShareNoteVisibility(t *testing.T) {
	ctx := context.WithValue(context.Background(), dependency.DepCtx{}, stubShareTestDep{})

	hasher, err := hashid.New("test-salt")
	require.NoError(t, err)
	base, err := url.Parse("https://drive.example.com")
	require.NoError(t, err)

	ownerGroup := &ent.Group{ID: 1, Name: "Admin", Permissions: &boolset.BooleanSet{}, Settings: &types.GroupSetting{}}
	anonPerms := &boolset.BooleanSet{}
	boolset.Sets(map[types.GroupPermission]bool{types.GroupPermissionIsAnonymous: true}, anonPerms)
	anonGroup := &ent.Group{ID: 3, Name: "Anonymous", Permissions: anonPerms, Settings: &types.GroupSetting{}}

	owner := &ent.User{ID: 10, Nick: "Alice", Settings: &types.UserSetting{}, Edges: ent.UserEdges{Group: ownerGroup}}
	otherUser := &ent.User{ID: 20, Nick: "Bob", Settings: &types.UserSetting{}, Edges: ent.UserEdges{Group: ownerGroup}}
	anonymous := &ent.User{ID: 0, Nick: "Guest", Settings: &types.UserSetting{}, Edges: ent.UserEdges{Group: anonGroup}}

	shareModel := &ent.Share{
		ID:       42,
		Password: "secret",
		Props: &types.ShareProps{
			ShareView:  true,
			ShowReadMe: true,
			Note:       "Client A - 30d download only",
		},
	}

	t.Run("owner sees private note", func(t *testing.T) {
		got := BuildShare(ctx, shareModel, base, hasher, owner, owner, "Deliverables", types.FileTypeFolder, true, false)
		require.Equal(t, "Client A - 30d download only", got.Note)
	})

	t.Run("other logged-in user does not see note even when unlocked", func(t *testing.T) {
		got := BuildShare(ctx, shareModel, base, hasher, otherUser, owner, "Deliverables", types.FileTypeFolder, true, false)
		require.Empty(t, got.Note)
	})

	t.Run("anonymous visitor does not see note even when unlocked", func(t *testing.T) {
		got := BuildShare(ctx, shareModel, base, hasher, anonymous, owner, "Deliverables", types.FileTypeFolder, true, false)
		require.Empty(t, got.Note)
	})
}
