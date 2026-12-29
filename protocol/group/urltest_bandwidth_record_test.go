package group

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/service"

	"github.com/stretchr/testify/require"
)

type fakeBandwidthCache struct {
	adapter.CacheFile
	records map[string][]byte
}

func (c *fakeBandwidthCache) LoadURLTestBandwidth(group string) []byte {
	return c.records[group]
}

func (c *fakeBandwidthCache) LoadSelected(group string) string {
	return ""
}

func (c *fakeBandwidthCache) StoreURLTestBandwidth(group string, records []byte) error {
	c.records[group] = records
	return nil
}

type fakeNetworkManager struct {
	adapter.NetworkManager
	interfaceType C.InterfaceType
	expensive     bool
}

func (m *fakeNetworkManager) DefaultNetworkInterface() *adapter.NetworkInterface {
	return &adapter.NetworkInterface{Type: m.interfaceType, Expensive: m.expensive}
}

func (m *fakeNetworkManager) NetworkInterfaces() []adapter.NetworkInterface {
	return []adapter.NetworkInterface{*m.DefaultNetworkInterface()}
}

func newRecordTestMonitor(t *testing.T, cacheFile adapter.CacheFile, networkManager adapter.NetworkManager) *bandwidthMonitor {
	urlTest := newBandwidthTestURLTest(t, newLimitedOutbound("a", 10), newLimitedOutbound("b", 10), newLimitedOutbound("c", 100))
	ctx := service.ContextWithDefaultRegistry(context.Background())
	if cacheFile != nil {
		ctx = service.ContextWith(ctx, cacheFile)
	}
	if networkManager != nil {
		ctx = service.ContextWith(ctx, networkManager)
	}
	urlTest.group.ctx = ctx
	monitor := urlTest.group.bandwidth
	monitor.groupTag = "group"
	monitor.start()
	return monitor
}

func (m *bandwidthMonitor) testRecord(tag string) bandwidthRecord {
	return m.records.load(tag, time.Now())
}

func TestBandwidthRecordFades(t *testing.T) {
	t.Parallel()
	start := time.Now()
	record := bandwidthRecord{Losses: 3, Updated: start.Round(0)}
	for day, expected := range []float64{0.25, 0.4, 0.571, 0.727, 0.842, 0.914} {
		require.InDelta(t, expected, record.at(start.Add(time.Duration(day)*24*time.Hour)).winRate(), 0.001)
	}
	require.EqualValues(t, 1, bandwidthRecord{}.at(start).winRate(), "an unknown outbound must not be penalized")
	require.InDelta(t, 0.917, bandwidthRecord{Wins: 10, Losses: 1}.winRate(), 0.001)
	require.EqualValues(t, 3, record.at(start.Add(-time.Hour)).Losses, "a clock that was set back must not add losses")
}

func TestURLTestBandwidthRecordLosses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		monitor := newRecordTestMonitor(t, nil, nil)
		monitor.storeFailure("a", 10*testMbps, time.Now())
		monitor.storeFailure("a", 10*testMbps, time.Now())
		monitor.storeFailure("b", 5*testMbps, time.Now())
		require.Zero(t, monitor.testRecord("a").Losses, "the local network may be slow until an outbound passes")

		monitor.storePass("b", 30*testMbps, time.Now())
		require.EqualValues(t, 1, monitor.testRecord("a").Losses, "a repeated failure must count once")
		require.EqualValues(t, 10*testMbps, monitor.testRecord("a").Speed)
		require.Zero(t, monitor.testRecord("b").Losses, "an outbound must not confirm its own loss")
		for range 10 {
			monitor.storePass("b", 30*testMbps, time.Now())
		}
		require.EqualValues(t, 1, monitor.testRecord("b").Wins, "steady traffic must count once")

		monitor.storeFailure("c", 5*testMbps, time.Now())
		monitor.reset()
		monitor.storePass("b", 30*testMbps, time.Now())
		require.Zero(t, monitor.testRecord("c").Losses, "a pass on another network must not confirm a loss")
		require.InDelta(t, 209.7, monitor.penalty("a"), 1, "the win rate must be used after a network change")
	})
}

func TestURLTestBandwidthRecordConnectionTypes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		network := &fakeNetworkManager{interfaceType: C.InterfaceTypeWIFI}
		monitor := newRecordTestMonitor(t, nil, network)
		monitor.storeFailure("a", 10*testMbps, time.Now())
		monitor.storePass("c", 30*testMbps, time.Now())
		network.interfaceType = C.InterfaceTypeCellular
		monitor.reset()
		require.Zero(t, monitor.penalty("a"))
		network.interfaceType = C.InterfaceTypeWIFI
		monitor.reset()
		require.NotZero(t, monitor.penalty("a"))
	})
}

type fakeOutboundManager struct {
	adapter.OutboundManager
}

func (m *fakeOutboundManager) Outbound(tag string) (adapter.Outbound, bool) {
	return newFakeOutbound(tag), true
}

func TestURLTestBandwidthRecordLoadedOnStart(t *testing.T) {
	t.Parallel()
	cacheFile := &fakeBandwidthCache{records: map[string][]byte{
		"group": []byte(`{"target": 2500000, "entries": {"other": {"a": {"losses": 1, "speed": 1250000, "updated": "2100-01-01T00:00:00Z"}}}}`),
	}}
	ctx := service.ContextWithDefaultRegistry(context.Background())
	ctx = service.ContextWithPtr(ctx, urltest.NewHistoryStorage())
	ctx = service.ContextWith[adapter.CacheFile](ctx, cacheFile)
	ctx = service.ContextWith[adapter.OutboundManager](ctx, &fakeOutboundManager{})
	logger := log.NewNOPFactory().Logger()
	detour, err := NewURLTest(ctx, nil, logger, "group", option.URLTestOutboundOptions{
		Outbounds: []string{"a", "b"},
		Bandwidth: parseBandwidthOptions(t, `{"target": "20 Mbps", "url": "http://example.com/file"}`),
	})
	require.NoError(t, err)
	urlTest := detour.(*URLTest)
	require.NoError(t, urlTest.Start(adapter.StartStateStart, adapter.NewScope(ctx, logger)))
	require.InDelta(t, 209.7, urlTest.group.bandwidth.penalty("a"), 1)
	require.Zero(t, urlTest.group.bandwidth.penalty("b"))
}

func TestURLTestBandwidthRecordRestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cacheFile := &fakeBandwidthCache{records: make(map[string][]byte)}
		monitor := newRecordTestMonitor(t, cacheFile, nil)
		monitor.access.Lock()
		monitor.storeFailure("a", 10*testMbps, time.Now())
		monitor.storePass("c", 30*testMbps, time.Now())
		monitor.access.Unlock()
		synctest.Wait()

		time.Sleep(24 * time.Hour)
		restarted := newRecordTestMonitor(t, cacheFile, nil)
		require.InDelta(t, 0.5, restarted.testRecord("a").Losses, 0.001, "losses must fade while not running")
		require.InDelta(t, 139.8, restarted.penalty("a"), 1)

		monitor.target *= 2
		monitor.access.Lock()
		monitor.saveRecords()
		monitor.access.Unlock()
		synctest.Wait()
		require.Empty(t, newRecordTestMonitor(t, cacheFile, nil).records.entries, "records of another target must be dropped")

		cacheFile.records["group"] = []byte("{")
		require.Empty(t, newRecordTestMonitor(t, cacheFile, nil).records.entries)
	})
}
