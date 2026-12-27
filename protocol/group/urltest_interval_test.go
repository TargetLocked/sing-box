package group

import (
	"context"
	"fmt"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/pause"

	"github.com/stretchr/testify/require"
)

type slowOutbound struct {
	*countingOutbound
	delay time.Duration
}

func (o *slowOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	time.Sleep(o.delay)
	return o.countingOutbound.DialContext(ctx, network, destination)
}

func newSlowOutbounds(count int, delay time.Duration) []*slowOutbound {
	outbounds := make([]*slowOutbound, 0, count)
	for i := range count {
		outbounds = append(outbounds, &slowOutbound{
			countingOutbound: &countingOutbound{fakeOutbound: newFakeOutbound(fmt.Sprint("detour-", i))},
			delay:            delay,
		})
	}
	return outbounds
}

func newIntervalTestGroup(history *urltest.HistoryStorage, outbounds []*slowOutbound) *URLTestGroup {
	members := make([]adapter.Outbound, 0, len(outbounds))
	for _, detour := range outbounds {
		members = append(members, detour)
	}
	group := newPinTestURLTest(members...).group
	group.history = history
	group.interval = 3 * time.Minute
	group.idleTimeout = 24 * time.Hour
	group.close = make(chan struct{})
	group.pause = service.FromContext[pause.Manager](pause.WithDefaultManager(context.Background()))
	return group
}

func TestURLTestEveryInterval(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		count int
		delay time.Duration
	}{
		{"instant", 1, 0},
		{"typical", 3, 200 * time.Millisecond},
		{"queued", 35, 10 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				outbounds := newSlowOutbounds(test.count, test.delay)
				group := newIntervalTestGroup(urltest.NewHistoryStorage(), outbounds)
				group.PostStart()
				group.Touch()
				time.Sleep(20*group.interval + time.Minute)
				require.NoError(t, group.Close())
				for _, detour := range outbounds {
					require.EqualValues(t, 21, detour.dials.Load(), "outbounds must be tested at the start and at every interval")
				}
			})
		})
	}
}

func TestURLTestDueDespiteTickJitter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		outbounds := newSlowOutbounds(1, 0)
		group := newIntervalTestGroup(urltest.NewHistoryStorage(), outbounds)
		group.CheckOutbounds(context.Background(), false)
		time.Sleep(group.interval - 50*time.Millisecond)
		group.CheckOutbounds(context.Background(), false)
		require.EqualValues(t, 2, outbounds[0].dials.Load())
	})
}

func TestURLTestSharedBetweenGroups(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		outbounds := newSlowOutbounds(1, 200*time.Millisecond)
		history := urltest.NewHistoryStorage()
		groups := []*URLTestGroup{newIntervalTestGroup(history, outbounds), newIntervalTestGroup(history, outbounds)}
		for _, group := range groups {
			group.PostStart()
			group.Touch()
			time.Sleep(time.Minute)
		}
		time.Sleep(20*groups[0].interval - time.Minute)
		for _, group := range groups {
			require.NoError(t, group.Close())
		}
		require.EqualValues(t, 21, outbounds[0].dials.Load(), "a second group must not test a shared outbound again")
	})
}
