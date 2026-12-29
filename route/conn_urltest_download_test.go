package route

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/stretchr/testify/require"
)

var _ adapter.URLTestDownloadObserver = (*downloadObserverGroup)(nil)

type downloadObserverGroup struct {
	*observerGroup
	disabled bool
	outbound string
	received atomic.Int64
}

func (g *downloadObserverGroup) DownloadCounter(outbound adapter.Outbound) N.CountFunc {
	g.outbound = outbound.Tag()
	if g.disabled {
		return nil
	}
	return func(n int64) { g.received.Add(n) }
}

type pipeOutbound struct {
	*testOutbound
	conn net.Conn
}

func (o *pipeOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return o.conn, nil
}

func (o *pipeOutbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return bufio.NewUnbindPacketConn(o.conn), nil
}

// Connections that do not use a group must be counted too, if a group tracks their outbound.
func TestConnectionManagerCountsDownloadWithoutGroup(t *testing.T) {
	t.Parallel()
	manager := newURLTestConnectionManager()
	chain := []adapter.Outbound{newTestOutbound(nil)}
	require.Empty(t, manager.urlTestDownloadCounters(chain))
	require.Empty(t, manager.urlTestDownloadCounters(nil))
	downloads := manager.urlTestHistory.TrackDownloads(chain[0].Tag())
	counters := manager.urlTestDownloadCounters(chain)
	require.Len(t, counters, 1)
	counters[0](100)
	require.EqualValues(t, 100, downloads.Load())
}

// Only received data must be counted, by every group in the chain that asks for it.
func TestConnectionManagerCountsURLTestDownload(t *testing.T) {
	t.Parallel()
	for _, network := range []string{N.NetworkTCP, N.NetworkUDP} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()
			remote, remotePeer := net.Pipe()
			local, localPeer := net.Pipe()
			defer remotePeer.Close()
			defer localPeer.Close()
			detour := &pipeOutbound{newTestOutbound(nil), remote}
			outer := &downloadObserverGroup{observerGroup: newObserverGroup("outer")}
			inner := &downloadObserverGroup{observerGroup: newObserverGroup("inner")}
			disabled := &downloadObserverGroup{observerGroup: newObserverGroup("disabled"), disabled: true}
			metadata := adapter.InboundContext{
				Destination:   M.ParseSocksaddrHostPort("example.com", 12345),
				OutboundChain: []adapter.Outbound{outer, disabled, inner, detour},
			}
			manager := newURLTestConnectionManager()
			downloads := manager.urlTestHistory.TrackDownloads("detour")
			if network == N.NetworkTCP {
				go manager.NewConnection(context.Background(), detour, local, metadata, nil)
			} else {
				go manager.NewPacketConnection(context.Background(), detour, bufio.NewUnbindPacketConn(local), metadata, nil)
			}
			deadline := time.Now().Add(5 * time.Second)
			for _, conn := range []net.Conn{localPeer, remotePeer} {
				require.NoError(t, conn.SetDeadline(deadline))
			}
			transfer := func(from net.Conn, to net.Conn, size int) {
				_, err := from.Write(make([]byte, size))
				require.NoError(t, err)
				_, err = io.ReadFull(to, make([]byte, size))
				require.NoError(t, err)
			}
			transfer(localPeer, remotePeer, 300)
			transfer(remotePeer, localPeer, 700)
			transfer(remotePeer, localPeer, 500)
			for _, group := range []*downloadObserverGroup{outer, inner} {
				require.Equal(t, "detour", group.outbound)
				require.Eventually(t, func() bool { return group.received.Load() == 1200 }, 5*time.Second, time.Millisecond)
			}
			require.EqualValues(t, 1200, downloads.Load(), "the total must be counted once")
		})
	}
}
