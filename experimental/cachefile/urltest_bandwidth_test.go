package cachefile

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"

	"github.com/stretchr/testify/require"
)

func TestURLTestBandwidth(t *testing.T) {
	t.Parallel()
	for _, cacheID := range []string{"", "id"} {
		options := option.CacheFileOptions{Path: filepath.Join(t.TempDir(), "cache.db"), CacheID: cacheID}
		open := func() (*CacheFile, *adapter.Scope) {
			cacheFile := New(context.Background(), log.NewNOPFactory().Logger(), options)
			scope := adapter.NewScope(context.Background(), log.NewNOPFactory().Logger())
			require.NoError(t, cacheFile.Start(adapter.StartStateInitialize, scope))
			return cacheFile, scope
		}
		cacheFile, scope := open()
		require.Nil(t, cacheFile.LoadURLTestBandwidth("group"))
		require.NoError(t, cacheFile.StoreURLTestBandwidth("group", []byte("records")))
		require.NoError(t, scope.Close())

		cacheFile, scope = open()
		require.Equal(t, "records", string(cacheFile.LoadURLTestBandwidth("group")), "records must survive a restart")
		require.Nil(t, cacheFile.LoadURLTestBandwidth("other"))
		require.NoError(t, scope.Close())
	}
}
