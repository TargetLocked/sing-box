package group

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/pause"

	"github.com/stretchr/testify/require"
)

type countingOutbound struct {
	*fakeOutbound
	dials atomic.Int32
}

func (o *countingOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	o.dials.Add(1)
	return o.fakeOutbound.DialContext(ctx, network, destination)
}

func newFailureTestURLTest(maxSuccessiveFailures uint16) (*URLTest, *countingOutbound) {
	detour := &countingOutbound{fakeOutbound: newFakeOutbound("detour")}
	urlTest := newPinTestURLTest(adapter.Outbound(detour))
	urlTest.group.pause = service.FromContext[pause.Manager](pause.WithDefaultManager(context.Background()))
	urlTest.group.maxSuccessiveFailures = maxSuccessiveFailures
	return urlTest, detour
}

func TestURLTestEnforcedAfterFailures(t *testing.T) {
	t.Parallel()
	urlTest, detour := newFailureTestURLTest(2)
	group := urlTest.group

	urlTest.OnDialFailure()
	urlTest.OnDialFailure()
	require.EqualValues(t, 2, group.failCount.Load(), "failures up to the limit must not enforce a test")

	urlTest.OnDialFailure()
	require.Zero(t, group.failCount.Load(), "counting must restart once a test is enforced")
	require.Eventually(t, func() bool {
		return group.history.LoadURLTestHistory("detour") != nil
	}, 5*time.Second, 5*time.Millisecond, "exceeding the limit must enforce a test")
	require.EqualValues(t, 1, detour.dials.Load())
}

func TestURLTestEnforcedIgnoresInterval(t *testing.T) {
	t.Parallel()
	urlTest, detour := newFailureTestURLTest(1)
	storeDelay(urlTest.group.history, "detour", 10)

	urlTest.OnDialFailure()
	urlTest.OnDialFailure()
	require.Eventually(t, func() bool {
		return detour.dials.Load() == 1
	}, 5*time.Second, 5*time.Millisecond, "an outbound with recent results must be tested again")
}

func TestURLTestFailuresResetBySuccess(t *testing.T) {
	t.Parallel()
	urlTest, _ := newFailureTestURLTest(2)
	group := urlTest.group

	urlTest.OnDialFailure()
	urlTest.OnDialFailure()
	urlTest.OnDialSuccess()
	require.Zero(t, group.failCount.Load())
	urlTest.OnDialFailure()
	require.EqualValues(t, 1, group.failCount.Load(), "only successive failures count")
}

func TestURLTestFailuresIgnored(t *testing.T) {
	t.Parallel()

	disabled, _ := newFailureTestURLTest(0)
	disabled.OnDialFailure()
	require.Zero(t, disabled.group.failCount.Load(), "0 must disable counting")

	checking, _ := newFailureTestURLTest(2)
	checking.group.checking.Store(true)
	checking.OnDialFailure()
	require.Zero(t, checking.group.failCount.Load(), "failures during a test must not count")

	paused, _ := newFailureTestURLTest(2)
	paused.group.pause.NetworkPause()
	paused.OnDialFailure()
	require.Zero(t, paused.group.failCount.Load(), "failures without network must not count")
	paused.group.pause.NetworkWake()
	paused.group.pause.DevicePause()
	paused.OnDialFailure()
	require.Zero(t, paused.group.failCount.Load(), "failures while the device sleeps must not count")
	paused.group.pause.DeviceWake()
	paused.OnDialFailure()
	require.EqualValues(t, 1, paused.group.failCount.Load())
}

// Dials made through the group itself, e.g. when it is used as a detour.
func TestURLTestFailuresFromGroupDial(t *testing.T) {
	t.Parallel()
	urlTest, detour := newFailureTestURLTest(5)
	group := urlTest.group
	destination := M.ParseSocksaddrHostPort("example.com", 443)

	detour.unavailable = true
	_, err := urlTest.DialContext(context.Background(), N.NetworkTCP, destination)
	require.Error(t, err)
	require.EqualValues(t, 1, group.failCount.Load())

	_, err = urlTest.ListenPacket(context.Background(), destination)
	require.Error(t, err)
	require.EqualValues(t, 2, group.failCount.Load())

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = urlTest.DialContext(canceled, N.NetworkTCP, destination)
	require.Error(t, err)
	require.EqualValues(t, 2, group.failCount.Load(), "canceled dials must not count")

	detour.unavailable = false
	conn, err := urlTest.DialContext(context.Background(), N.NetworkTCP, destination)
	require.NoError(t, err)
	conn.Close()
	require.Zero(t, group.failCount.Load())
}
