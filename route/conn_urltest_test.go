package route

import (
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/dialer"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/common/bufio"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/stretchr/testify/require"
)

var (
	_ adapter.URLTestGroup         = (*observerGroup)(nil)
	_ adapter.URLTestDialObserver  = (*observerGroup)(nil)
	_ dialer.ParallelNetworkDialer = (*parallelTestOutbound)(nil)
)

// observerGroup stands in for a urltest group and counts the dial results it is notified of.
type observerGroup struct {
	outbound.Adapter
	N.Dialer
	successes int
	failures  int
}

func newObserverGroup(tag string) *observerGroup {
	return &observerGroup{Adapter: outbound.NewAdapter(C.TypeURLTest, tag, []string{N.NetworkTCP, N.NetworkUDP}, nil)}
}

func (g *observerGroup) All() []string                            { return nil }
func (g *observerGroup) Selected(network string) adapter.Outbound { return nil }
func (g *observerGroup) AttachConnection(closer io.Closer) func() { return func() {} }
func (g *observerGroup) PerformUpdateCheck()                      {}
func (g *observerGroup) OnDialSuccess()                           { g.successes++ }
func (g *observerGroup) OnDialFailure(ctx context.Context) {
	if ctx.Err() == nil {
		g.failures++
	}
}

func (g *observerGroup) URLTest(context.Context) (map[string]uint16, error) {
	return nil, nil
}

type testOutbound struct {
	outbound.Adapter
	err error
}

func newTestOutbound(err error) *testOutbound {
	return &testOutbound{
		Adapter: outbound.NewAdapter("test", "detour", []string{N.NetworkTCP, N.NetworkUDP}, nil),
		err:     err,
	}
}

func (o *testOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if o.err != nil {
		return nil, o.err
	}
	return closedPipe(), nil
}

func (o *testOutbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	if o.err != nil {
		return nil, o.err
	}
	return bufio.NewUnbindPacketConn(closedPipe()), nil
}

type parallelTestOutbound struct {
	*testOutbound
}

func (o *parallelTestOutbound) DialParallelNetwork(ctx context.Context, network string, destination M.Socksaddr, destinationAddresses []netip.Addr, strategy *C.NetworkStrategy, fallbackDelay time.Duration) (net.Conn, error) {
	return o.DialContext(ctx, network, destination)
}

func (o *parallelTestOutbound) ListenSerialNetworkPacket(ctx context.Context, destination M.Socksaddr, destinationAddresses []netip.Addr, strategy *C.NetworkStrategy) (net.PacketConn, netip.Addr, error) {
	conn, err := o.ListenPacket(ctx, destination)
	return conn, netip.Addr{}, err
}

// closedPipe returns a connection whose peer is gone, so that connection copies end at once.
func closedPipe() net.Conn {
	conn, peer := net.Pipe()
	peer.Close()
	return conn
}

func newURLTestConnectionManager() *ConnectionManager {
	return &ConnectionManager{
		logger:         log.NewNOPFactory().Logger(),
		urlTestHistory: urltest.NewHistoryStorage(),
	}
}

// Every way ConnectionManager opens a remote connection must report its result to all urltest groups in the chain.
func TestConnectionManagerReportsURLTestDials(t *testing.T) {
	t.Parallel()
	domain := M.ParseSocksaddrHostPort("example.com", 12345)
	addresses := []netip.Addr{netip.MustParseAddr("192.0.2.1")}
	for _, path := range []struct {
		name     string
		packet   bool
		parallel bool
		metadata adapter.InboundContext
	}{
		{name: "tcp", metadata: adapter.InboundContext{Destination: domain}},
		{name: "tcp addresses", metadata: adapter.InboundContext{Destination: domain, DestinationAddresses: addresses}},
		{name: "tcp parallel", parallel: true, metadata: adapter.InboundContext{Destination: domain}},
		{name: "udp", packet: true, metadata: adapter.InboundContext{Destination: domain}},
		{name: "udp addresses", packet: true, metadata: adapter.InboundContext{Destination: domain, DestinationAddresses: addresses}},
		{name: "udp parallel", packet: true, parallel: true, metadata: adapter.InboundContext{Destination: domain}},
		{name: "udp connect", packet: true, metadata: adapter.InboundContext{Destination: domain, UDPConnect: true}},
		{name: "udp connect addresses", packet: true, metadata: adapter.InboundContext{Destination: domain, DestinationAddresses: addresses, UDPConnect: true}},
		{name: "udp connect parallel", packet: true, parallel: true, metadata: adapter.InboundContext{Destination: domain, UDPConnect: true}},
	} {
		for _, result := range []struct {
			name      string
			err       error
			canceled  bool
			successes int
			failures  int
			dropped   bool
		}{
			{name: "success", successes: 1},
			{name: "failure", err: E.New("unavailable"), failures: 1, dropped: true},
			{name: "timeout", err: os.ErrDeadlineExceeded, failures: 1},
			{name: "reset", err: syscall.ECONNRESET, failures: 1},
			{name: "canceled", err: context.Canceled, canceled: true},
		} {
			t.Run(path.name+"/"+result.name, func(t *testing.T) {
				t.Parallel()
				manager := newURLTestConnectionManager()
				outer, inner := newObserverGroup("outer"), newObserverGroup("inner")
				leaf := newTestOutbound(result.err)
				var this adapter.Outbound = leaf
				if path.parallel {
					this = &parallelTestOutbound{leaf}
				}
				metadata := path.metadata
				metadata.OutboundChain = []adapter.Outbound{outer, inner, this}
				manager.urlTestHistory.StoreURLTestHistory("detour", &adapter.URLTestHistory{Time: time.Now(), Delay: 10})
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if result.canceled {
					cancel()
				}

				if path.packet {
					manager.NewPacketConnection(ctx, this, bufio.NewUnbindPacketConn(closedPipe()), metadata, nil)
				} else {
					manager.NewConnection(ctx, this, closedPipe(), metadata, nil)
				}

				for _, group := range []*observerGroup{outer, inner} {
					require.Equal(t, result.successes, group.successes, "successes of %s", group.Tag())
					require.Equal(t, result.failures, group.failures, "failures of %s", group.Tag())
				}
				require.Equal(t, result.dropped, manager.urlTestHistory.LoadURLTestHistory("detour") == nil,
					"only failures that can't be a timeout may drop the test result")
			})
		}
	}
}

// Without a urltest group in the chain, a failed dial must leave test results alone.
func TestConnectionManagerWithoutURLTestGroup(t *testing.T) {
	t.Parallel()
	manager := newURLTestConnectionManager()
	leaf := newTestOutbound(E.New("unavailable"))
	manager.urlTestHistory.StoreURLTestHistory("detour", &adapter.URLTestHistory{Time: time.Now(), Delay: 10})
	manager.NewConnection(context.Background(), leaf, closedPipe(), adapter.InboundContext{
		Destination:   M.ParseSocksaddrHostPort("example.com", 12345),
		OutboundChain: []adapter.Outbound{leaf},
	}, nil)
	require.NotNil(t, manager.urlTestHistory.LoadURLTestHistory("detour"))
}
