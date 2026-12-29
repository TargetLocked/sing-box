package group

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/pause"

	"github.com/stretchr/testify/require"
)

const testMbps = 1000 * 1000 / 8

// limitedOutbound serves a large file at a limited speed, or an HTTP error if speed is zero.
type limitedOutbound struct {
	*fakeOutbound
	speed  int
	probes atomic.Int32
}

func newLimitedOutbound(tag string, mbps int) *limitedOutbound {
	return &limitedOutbound{fakeOutbound: newFakeOutbound(tag), speed: mbps * testMbps}
}

func (o *limitedOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	o.probes.Add(1)
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			return
		}
		if o.speed == 0 {
			fmt.Fprint(server, "HTTP/1.1 429 Too Many Requests\r\nContent-Length: 0\r\n\r\n")
			return
		}
		fmt.Fprint(server, "HTTP/1.1 200 OK\r\nContent-Length: 100000000\r\n\r\n")
		for err == nil {
			time.Sleep(10 * time.Millisecond)
			_, err = server.Write(make([]byte, o.speed/100))
		}
	}()
	return client, nil
}

func parseBandwidthOptions(t *testing.T, content string) *option.URLTestBandwidthOptions {
	var options option.URLTestBandwidthOptions
	require.NoError(t, json.Unmarshal([]byte(content), &options))
	return &options
}

// newBandwidthTestURLTest creates a group with a target of 20 Mbps, in which earlier outbounds have a lower delay.
func newBandwidthTestURLTest(t *testing.T, outbounds ...*limitedOutbound) *URLTest {
	members := make([]adapter.Outbound, 0, len(outbounds))
	for _, detour := range outbounds {
		members = append(members, detour)
	}
	urlTest := newPinTestURLTest(members...)
	group := urlTest.group
	group.pause = service.FromContext[pause.Manager](pause.WithDefaultManager(context.Background()))
	bandwidth, err := newBandwidthMonitor(group.logger, parseBandwidthOptions(t, `{"target": "20 Mbps", "url": "http://example.com/file"}`))
	require.NoError(t, err)
	bandwidth.group = group
	group.bandwidth = bandwidth
	for i, detour := range outbounds {
		storeDelay(group.history, detour.Tag(), uint16(100*(i+1)))
	}
	group.performUpdateCheck()
	// Let the servers of finished probes notice that their connections are closed.
	t.Cleanup(func() { time.Sleep(time.Minute) })
	return urlTest
}

// receive simulates real traffic through an outbound.
func receive(urlTest *URLTest, detour adapter.Outbound, mbps float64, duration time.Duration) {
	const tick = 100 * time.Millisecond
	counter := urlTest.DownloadCounter(detour)
	downloads := urlTest.group.history.LoadDownloads(detour.Tag())
	for range duration / tick {
		counter(int64(mbps * testMbps / 10))
		downloads.Add(int64(mbps * testMbps / 10))
		time.Sleep(tick)
	}
	synctest.Wait()
}

func selectedTag(urlTest *URLTest) string {
	return urlTest.Selected(N.NetworkTCP).Tag()
}

func TestURLTestBandwidthSwitchesFromSlow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		slow, good := newLimitedOutbound("slow", 3), newLimitedOutbound("good", 100)
		urlTest := newBandwidthTestURLTest(t, slow, good)
		monitor := urlTest.group.bandwidth
		require.Equal(t, "slow", selectedTag(urlTest))

		receive(urlTest, slow, 2, 4*time.Second)
		require.Zero(t, slow.probes.Load(), "a short slow transfer must not start a probe")
		receive(urlTest, slow, 2, 8*time.Second)
		require.EqualValues(t, 1, slow.probes.Load())
		require.Equal(t, "good", selectedTag(urlTest))
		// 1 MiB takes 1678 ms at 3+2 Mbps and 419 ms at the target.
		require.InDelta(t, 1258, monitor.penalty("slow"), 50)

		receive(urlTest, good, 30, 5*time.Second)
		require.Zero(t, good.probes.Load(), "fast real traffic must pass without a probe")
		require.True(t, monitor.results["good"].passed)

		receive(urlTest, slow, 2, time.Minute)
		require.EqualValues(t, 1, slow.probes.Load(), "an outbound that is not selected must not be probed")
		time.Sleep(monitor.expire)
		// One loss and no wins is a win rate of 50%.
		require.InDelta(t, 629, monitor.penalty("slow"), 50, "the win rate must be used without a result")
		urlTest.group.performUpdateCheck()
		require.Equal(t, "good", selectedTag(urlTest))
		time.Sleep(5 * 24 * time.Hour)
		urlTest.group.performUpdateCheck()
		require.Equal(t, "slow", selectedTag(urlTest), "an outbound must get another chance")
	})
}

func TestURLTestBandwidthSeveralSlow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		urlTest := newBandwidthTestURLTest(t, newLimitedOutbound("a", 3), newLimitedOutbound("b", 4), newLimitedOutbound("good", 100))
		for range 20 {
			receive(urlTest, urlTest.Selected(N.NetworkTCP), 2, time.Second)
		}
		require.Equal(t, "good", selectedTag(urlTest), "slow outbounds must be replaced without waiting for the interval")
	})
}

func TestURLTestBandwidthFailureLastsUntilExpiry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		slow, good := newLimitedOutbound("slow", 10), newLimitedOutbound("good", 100)
		urlTest := newBandwidthTestURLTest(t, slow, good)
		monitor := urlTest.group.bandwidth
		monitor.storeFailure("slow", 10*testMbps, time.Now())
		// 1 MiB takes 839 ms at 10 Mbps and 419 ms at the target.
		require.InDelta(t, 419, monitor.penalty("slow"), 1)
		time.Sleep(monitor.expire - time.Second)
		require.InDelta(t, 419, monitor.penalty("slow"), 1)
		time.Sleep(time.Second)
		require.Zero(t, monitor.penalty("slow"), "a loss must not count before another outbound passes")

		urlTest.group.performUpdateCheck()
		require.Equal(t, "slow", selectedTag(urlTest))
		monitor.storeFailure("slow", 10*testMbps, time.Now())
		receive(urlTest, slow, 2, 10*time.Second)
		require.EqualValues(t, 1, slow.probes.Load(), "a failed outbound that is used must be probed again")
		require.Equal(t, "good", selectedTag(urlTest))
	})
}

func TestURLTestBandwidthStillSelectedAfterFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour, other := newLimitedOutbound("detour", 10), newLimitedOutbound("other", 100)
		urlTest := newBandwidthTestURLTest(t, detour, other)
		storeDelay(urlTest.group.history, "other", 5000)
		receive(urlTest, detour, 2, 50*time.Minute)
		require.Equal(t, "detour", selectedTag(urlTest))
		require.EqualValues(t, 3, detour.probes.Load(), "repeated failures must pause probing")
	})
}

func TestURLTestBandwidthSteadyPassKeepsPause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour, other := newLimitedOutbound("detour", 10), newLimitedOutbound("other", 100)
		urlTest := newBandwidthTestURLTest(t, detour, other)
		storeDelay(urlTest.group.history, "other", 5000)
		receive(urlTest, other, 30, 5*time.Second)
		// Connections that still use the other outbound pass all the time.
		counters := []N.CountFunc{urlTest.DownloadCounter(detour), urlTest.DownloadCounter(other)}
		for range 50 * 60 * 10 {
			counters[0](2 * testMbps / 10)
			counters[1](30 * testMbps / 10)
			time.Sleep(100 * time.Millisecond)
		}
		synctest.Wait()
		require.Equal(t, "detour", selectedTag(urlTest))
		require.EqualValues(t, 3, detour.probes.Load(), "an outbound that passed before must not end the pause")
	})
}

func TestURLTestBandwidthProbePasses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 100)
		urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		receive(urlTest, detour, 2, time.Hour)
		require.EqualValues(t, 1, detour.probes.Load(), "an outbound that passed must not be probed until its result expires")
		require.Equal(t, "detour", selectedTag(urlTest), "a slow site must not get the outbound penalized")
	})
}

func TestURLTestBandwidthRealTrafficOverridesFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 3)
		urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		receive(urlTest, detour, 2, 12*time.Second)
		require.NotZero(t, urlTest.group.bandwidth.penalty("detour"))
		receive(urlTest, detour, 25, 5*time.Second)
		require.Zero(t, urlTest.group.bandwidth.penalty("detour"))
	})
}

func TestURLTestBandwidthNoProbe(t *testing.T) {
	t.Parallel()
	slowTraffic := func(urlTest *URLTest, detour adapter.Outbound) {
		receive(urlTest, detour, 2, time.Minute)
	}
	for _, test := range []struct {
		name    string
		prepare func(urlTest *URLTest)
		traffic func(urlTest *URLTest, detour adapter.Outbound)
	}{
		{name: "idle", traffic: func(urlTest *URLTest, detour adapter.Outbound) {
			receive(urlTest, detour, 0.03, time.Minute)
		}},
		{name: "bursts", traffic: func(urlTest *URLTest, detour adapter.Outbound) {
			for range 10 {
				receive(urlTest, detour, 5, 2*time.Second)
				time.Sleep(4 * time.Second)
			}
		}},
		{name: "not selected", traffic: func(urlTest *URLTest, detour adapter.Outbound) {
			receive(urlTest, urlTest.group.outbounds[1], 2, time.Minute)
		}},
		{name: "pinned", traffic: slowTraffic, prepare: func(urlTest *URLTest) {
			urlTest.group.pinned.Store(urlTest.group.outbounds[0])
		}},
		{name: "no alternative", traffic: slowTraffic, prepare: func(urlTest *URLTest) {
			urlTest.group.outbounds = urlTest.group.outbounds[:1]
		}},
		{name: "device paused", traffic: slowTraffic, prepare: func(urlTest *URLTest) {
			urlTest.group.pause.DevicePause()
		}},
		{name: "closed", traffic: slowTraffic, prepare: func(urlTest *URLTest) {
			urlTest.group.closed.Store(true)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				selected, other := newLimitedOutbound("selected", 3), newLimitedOutbound("other", 3)
				urlTest := newBandwidthTestURLTest(t, selected, other)
				if test.prepare != nil {
					test.prepare(urlTest)
				}
				test.traffic(urlTest, selected)
				require.Zero(t, selected.probes.Load()+other.probes.Load())
				require.Empty(t, urlTest.group.bandwidth.results)
			})
		})
	}
}

func TestURLTestBandwidthBufferedData(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 3)
		urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		counter := urlTest.DownloadCounter(detour)
		counter(10_000_000)
		time.Sleep(1100 * time.Millisecond)
		receive(urlTest, detour, 2, 2*time.Second)
		require.Empty(t, urlTest.group.bandwidth.results, "data that was buffered before must not pass the outbound")
		counter(10_000_000)
		receive(urlTest, detour, 2, 2*time.Second)
		require.Empty(t, urlTest.group.bandwidth.results, "neither must it if other traffic was steady")
	})
}

func TestURLTestBandwidthRealTrafficPassesDuringProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 1)
		urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		monitor := urlTest.group.bandwidth
		receive(urlTest, detour, 1, 6*time.Second)
		require.True(t, monitor.probing)
		// Only the group counts this, so that the probe itself does not see it.
		counter := urlTest.DownloadCounter(detour)
		for range 40 {
			counter(30 * testMbps / 10)
			time.Sleep(100 * time.Millisecond)
		}
		synctest.Wait()
		require.False(t, monitor.probing)
		require.True(t, monitor.results["detour"].passed)
		require.Zero(t, monitor.failures)
	})
}

func TestURLTestBandwidthSelectedForUDP(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tcpOnly, slow := newLimitedOutbound("tcp", 100), newLimitedOutbound("slow", 3)
		tcpOnly.fakeOutbound = newFakeOutbound("tcp", N.NetworkTCP)
		urlTest := newBandwidthTestURLTest(t, tcpOnly, slow, newLimitedOutbound("good", 100))
		require.Equal(t, "tcp", selectedTag(urlTest))
		require.Equal(t, "slow", urlTest.Selected(N.NetworkUDP).Tag())
		receive(urlTest, slow, 2, 10*time.Second)
		require.Equal(t, "good", urlTest.Selected(N.NetworkUDP).Tag())
		require.Equal(t, "tcp", selectedTag(urlTest))
	})
}

// sharedOutbound divides its speed between the open connections.
type sharedOutbound struct {
	*limitedOutbound
	open atomic.Int64
}

func (o *sharedOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			return
		}
		o.open.Add(1)
		defer o.open.Add(-1)
		_, err = fmt.Fprint(server, "HTTP/1.1 200 OK\r\nContent-Length: 100000000\r\n\r\n")
		for err == nil {
			time.Sleep(10 * time.Millisecond)
			_, err = server.Write(make([]byte, int64(o.speed/100)/o.open.Load()))
		}
	}()
	return client, nil
}

func TestURLTestBandwidthGroupsShareOutbound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		shared := &sharedOutbound{limitedOutbound: newLimitedOutbound("shared", 30)}
		var groups []*URLTest
		for range 2 {
			urlTest := newBandwidthTestURLTest(t, shared.limitedOutbound, newLimitedOutbound("other", 100))
			if len(groups) > 0 {
				urlTest.group.history = groups[0].group.history
			}
			urlTest.group.bandwidth.counter(shared)
			groups = append(groups, urlTest)
		}
		for _, urlTest := range groups {
			monitor := urlTest.group.bandwidth
			monitor.startProbe(monitor.meters["shared"], 0, 0)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		for _, urlTest := range groups {
			require.True(t, urlTest.group.bandwidth.results["shared"].passed, "probes of two groups must not fail each other")
		}
	})
}

func TestURLTestBandwidthNestedGroupsCountOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 100)
		inner := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		outer := newBandwidthTestURLTest(t, newLimitedOutbound("unused", 100))
		outer.group.history = inner.group.history
		client, server := net.Pipe()
		defer client.Close()
		go func() {
			server.Write(make([]byte, 1000))
			server.Close()
		}()
		conn := outer.group.countDownload(inner.group.countDownload(client, detour, N.NetworkTCP), inner, N.NetworkTCP)
		n, err := conn.Read(make([]byte, 1000))
		require.NoError(t, err)
		require.Equal(t, 1000, n)
		require.EqualValues(t, 1000, inner.group.history.LoadDownloads("detour").Load())
		require.EqualValues(t, 1000, outer.group.bandwidth.meters["detour"].windowBytes)
		require.EqualValues(t, 1000, inner.group.bandwidth.meters["detour"].windowBytes)
	})
}

func TestURLTestBandwidthRegainedCellular(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		interfaceType C.InterfaceType
		probes        int32
	}{
		{C.InterfaceTypeCellular, 3},
		{C.InterfaceTypeWIFI, 18},
	} {
		t.Run(test.interfaceType.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				detour := newLimitedOutbound("detour", 10)
				urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
				storeDelay(urlTest.group.history, "other", 5000)
				network := &fakeNetworkManager{interfaceType: test.interfaceType}
				urlTest.group.ctx = service.ContextWith[adapter.NetworkManager](service.ContextWithDefaultRegistry(context.Background()), network)
				monitor := urlTest.group.bandwidth
				monitor.start()
				for range 6 {
					receive(urlTest, detour, 2, 9*time.Minute+30*time.Second)
					monitor.reset()
				}
				require.Equal(t, test.probes, detour.probes.Load())
				network.interfaceType = C.InterfaceTypeOther
				monitor.reset()
				require.Empty(t, monitor.results)
				require.Zero(t, monitor.failures)
				require.Zero(t, monitor.pauses)
			})
		})
	}
}

func TestURLTestBandwidthSkipExpensive(t *testing.T) {
	t.Parallel()
	for _, expensive := range []bool{false, true} {
		t.Run(fmt.Sprint(expensive), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				detour := newLimitedOutbound("detour", 100)
				urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
				urlTest.group.ctx = service.ContextWith[adapter.NetworkManager](service.ContextWithDefaultRegistry(context.Background()), &fakeNetworkManager{expensive: expensive})
				urlTest.group.bandwidth.skipExpensive = true
				receive(urlTest, detour, 2, time.Minute)
				require.Equal(t, expensive, detour.probes.Load() == 0)
				receive(urlTest, detour, 30, 5*time.Second)
				require.True(t, urlTest.group.bandwidth.results["detour"].passed)
			})
		})
	}
}

// The monotonic clock stops while a phone sleeps.
func TestURLTestBandwidthUsesWallClock(t *testing.T) {
	t.Parallel()
	monitor, err := newBandwidthMonitor(log.NewNOPFactory().Logger(), parseBandwidthOptions(t, `{"target": "20 Mbps", "url": "http://example.com/file"}`))
	require.NoError(t, err)
	now := time.Now()
	require.NotEqual(t, now, now.Round(0))
	for range 3 {
		monitor.countFailure(now)
	}
	require.Equal(t, now.Round(0).Add(time.Hour), monitor.pausedUntil)
	require.True(t, monitor.isPaused(now))
	require.False(t, monitor.isPaused(now.Add(-24*time.Hour)), "a clock that was set back must not extend a pause")
	monitor.storeFailure("failed", 0, now)
	monitor.storePass("passed", 0, now)
	for _, tag := range []string{"failed", "passed"} {
		require.Equal(t, now.Round(0), monitor.results[tag].time)
		_, loaded := monitor.loadResult(tag, now.Add(-time.Second))
		require.True(t, loaded)
		_, loaded = monitor.loadResult(tag, now.Add(-24*time.Hour))
		require.False(t, loaded, "a clock that was set back must not keep a result")
	}
}

func TestURLTestBandwidthPause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		outbounds := []*limitedOutbound{
			newLimitedOutbound("a", 1), newLimitedOutbound("b", 8), newLimitedOutbound("c", 10),
			newLimitedOutbound("d", 1), newLimitedOutbound("e", 1),
		}
		urlTest := newBandwidthTestURLTest(t, outbounds...)
		monitor := urlTest.group.bandwidth
		probes := func() (count int) {
			for _, detour := range outbounds {
				count += int(detour.probes.Load())
			}
			return
		}
		use := func(duration time.Duration) {
			for range duration / (10 * time.Second) {
				receive(urlTest, urlTest.Selected(N.NetworkTCP), 0.5, 10*time.Second)
			}
		}
		use(10 * time.Minute)
		require.Equal(t, 3, probes(), "probing must pause after three failures in a row")
		require.Equal(t, "d", selectedTag(urlTest), "an outbound without a result is not penalized")
		require.NotZero(t, monitor.penalty("a"), "results must be kept during a pause")

		use(time.Hour)
		require.Equal(t, 4, probes(), "one more failure must pause probing again")
		use(90 * time.Minute)
		require.Equal(t, 4, probes(), "the second pause must be longer")

		// Real traffic that reaches the target ends the pause.
		receive(urlTest, outbounds[4], 30, 5*time.Second)
		require.False(t, time.Now().Before(monitor.pausedUntil))
		require.Zero(t, monitor.failures)

		// So does a network change, which also clears the results.
		monitor.pausedUntil = time.Now().Add(time.Hour)
		urlTest.group.pause.DevicePause()
		urlTest.InterfaceUpdated(context.Background())
		urlTest.group.pause.DeviceWake()
		require.Empty(t, monitor.results)
		require.False(t, time.Now().Before(monitor.pausedUntil))
	})
}

func TestURLTestBandwidthPauseDuration(t *testing.T) {
	t.Parallel()
	monitor, err := newBandwidthMonitor(log.NewNOPFactory().Logger(), parseBandwidthOptions(t, `{"target": "20 Mbps", "url": "http://example.com/file"}`))
	require.NoError(t, err)
	var pauses []time.Duration
	for range 7 {
		pauses = append(pauses, monitor.countFailure(time.Now()))
	}
	require.Equal(t, []time.Duration{0, 0, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 8 * time.Hour}, pauses)
}

func TestURLTestBandwidthNoVerdict(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 0)
		urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		monitor := urlTest.group.bandwidth
		receive(urlTest, detour, 2, 10*time.Second)
		require.EqualValues(t, 1, detour.probes.Load(), "each probe needs new slow traffic")
		require.Zero(t, monitor.penalty("detour"), "an HTTP error must not count as a slow outbound")
		require.Equal(t, "detour", selectedTag(urlTest))
		receive(urlTest, detour, 2, 10*time.Minute)
		require.EqualValues(t, 3, detour.probes.Load(), "a broken URL must pause probing")
	})
}

func TestURLTestBandwidthNetworkChangeDuringProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 1)
		urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		monitor := urlTest.group.bandwidth
		receive(urlTest, detour, 1, 6*time.Second)
		require.True(t, monitor.probing)
		monitor.reset()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.False(t, monitor.probing)
		require.Empty(t, monitor.results, "a probe that was running during a network change must be ignored")
		require.Zero(t, monitor.failures)
	})
}

func TestURLTestBandwidthOptions(t *testing.T) {
	t.Parallel()
	for _, content := range []string{
		`{}`,
		`{"target": 0}`,
		`{"target": "0 Mbps", "url": "http://example.com/file"}`,
		`{"url": "http://example.com/file", "pause_after": 5}`,
	} {
		monitor, err := newBandwidthMonitor(log.NewNOPFactory().Logger(), parseBandwidthOptions(t, content))
		require.NoError(t, err)
		require.Nil(t, monitor, content)
	}
	for _, content := range []string{
		`{"target": "20 Mbps"}`,
		`{"target": "20 Mbps", "url": "example.com/file"}`,
		`{"target": "20 Mbps", "url": "http://example.com/file", "probe_max_size": "2 MB"}`,
		`{"target": "20 Mbps", "url": "http://example.com/file", "expire": "-1h"}`,
		`{"target": "20 Mbps", "url": "http://example.com/file", "suspect_after": "-1s"}`,
		`{"target": "20 Mbps", "url": "http://example.com/file", "pause_duration": "-1h"}`,
		`{"target": "20 Mbps", "url": "http://example.com/file", "probe_timeout": "500ms"}`,
	} {
		_, err := NewURLTest(context.Background(), nil, log.NewNOPFactory().Logger(), C.TypeURLTest, option.URLTestOutboundOptions{
			Outbounds: []string{"detour"},
			Bandwidth: parseBandwidthOptions(t, content),
		})
		require.ErrorContains(t, err, "bandwidth.", content)
	}
	monitor, err := newBandwidthMonitor(log.NewNOPFactory().Logger(), parseBandwidthOptions(t, `{"target": "20 Mbps", "url": "http://example.com/file"}`))
	require.NoError(t, err)
	require.EqualValues(t, 3_000_000, monitor.probeMaxSize)
	require.EqualValues(t, 1<<20, monitor.referenceSize)
}

func TestURLTestBandwidthCountsGroupDials(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		detour := newLimitedOutbound("detour", 10)
		urlTest := newBandwidthTestURLTest(t, detour, newLimitedOutbound("other", 100))
		conn, err := urlTest.DialContext(t.Context(), N.NetworkTCP, M.ParseSocksaddr("example.com:80"))
		require.NoError(t, err)
		request, err := http.NewRequest(http.MethodGet, "http://example.com/file", nil)
		require.NoError(t, err)
		require.NoError(t, request.Write(conn))
		n, err := conn.Read(make([]byte, 1024))
		require.NoError(t, err)
		require.EqualValues(t, n, urlTest.group.bandwidth.meters["detour"].total.Load())
		conn.Close()
	})
}
