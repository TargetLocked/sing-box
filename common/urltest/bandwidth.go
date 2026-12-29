package urltest

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/ntp"
)

// BandwidthWindow is how long the target speed must be held to pass a probe.
const BandwidthWindow = 500 * time.Millisecond

type BandwidthProbeOptions struct {
	Link string
	// Target is the speed to reach, in bytes per second.
	Target uint64
	// MaxSize and Timeout end the download, whichever comes first.
	MaxSize uint64
	Timeout time.Duration
	// Downloads is the total size of data received through the outbound, to which the probe adds its own.
	// Other connections share the bandwidth with the probe, so their data counts towards the speed.
	Downloads *atomic.Int64
}

type BandwidthProbeResult struct {
	Passed bool
	// Speed is in bytes per second. It is only a lower bound if the probe passed.
	Speed uint64
	// Used is the size of the downloaded data, also set if the probe fails with an error.
	Used uint64
}

type bandwidthSample struct {
	time  time.Time
	total int64
}

// TrackDownloads returns the total size of data received through an outbound, and starts counting it if needed.
// It is shared by all groups, since they share the bandwidth of the outbound.
func (s *HistoryStorage) TrackDownloads(tag string) *atomic.Int64 {
	s.access.Lock()
	defer s.access.Unlock()
	downloads, loaded := s.downloads[tag]
	if !loaded {
		downloads = new(atomic.Int64)
		if s.downloads == nil {
			s.downloads = make(map[string]*atomic.Int64)
		}
		s.downloads[tag] = downloads
	}
	return downloads
}

// LoadDownloads is like TrackDownloads, but returns nil if the outbound is not tracked.
func (s *HistoryStorage) LoadDownloads(tag string) *atomic.Int64 {
	if s == nil {
		return nil
	}
	s.access.RLock()
	defer s.access.RUnlock()
	return s.downloads[tag]
}

// ProbeBandwidth downloads just enough of a file to tell whether detour reaches the target speed.
// An error means that the probe has no verdict.
func ProbeBandwidth(ctx context.Context, detour N.Dialer, options BandwidthProbeOptions) (result BandwidthProbeResult, err error) {
	parentCtx := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(C.TCPTimeout, cancel)
	defer timer.Stop()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return detour.DialContext(ctx, network, M.ParseSocksaddr(addr))
		},
		TLSClientConfig: &tls.Config{
			Time:    ntp.TimeFuncFromContext(ctx),
			RootCAs: adapter.RootPoolFromContext(ctx),
		},
		DisableCompression: true,
		DisableKeepAlives:  true,
	}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, options.Link, nil)
	if err != nil {
		return
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return result, E.New("unexpected HTTP status: ", response.Status)
	}
	if !timer.Stop() {
		return result, context.DeadlineExceeded
	}
	downloadCtx, cancelDownload := context.WithTimeout(ctx, options.Timeout)
	defer cancelDownload()
	stop := context.AfterFunc(downloadCtx, cancel)
	defer stop()

	downloads := options.Downloads
	if downloads == nil {
		downloads = new(atomic.Int64)
	}
	samples := []bandwidthSample{{time.Now(), downloads.Load()}}
	windowStart := 0
	buffer := make([]byte, 32*1024)
	for result.Used < options.MaxSize {
		var n int
		n, err = response.Body.Read(buffer)
		result.Used += uint64(n)
		now := bandwidthSample{time.Now(), downloads.Add(int64(n))}
		samples = append(samples, now)
		for now.time.Sub(samples[windowStart+1].time) >= BandwidthWindow {
			windowStart++
		}
		// A shorter window passes too, once it has the data of a full one.
		speed := speedBetween(samples[windowStart], now, BandwidthWindow)
		if speed >= options.Target {
			return BandwidthProbeResult{Passed: true, Speed: speed, Used: result.Used}, nil
		}
		if err != nil {
			break
		}
	}
	if err != nil && (parentCtx.Err() != nil || !errors.Is(downloadCtx.Err(), context.DeadlineExceeded)) {
		if errors.Is(err, io.EOF) {
			err = E.New("file ended before the speed was known")
		}
		return
	}
	// Leave out the first half, in which the connection is still speeding up.
	end := samples[len(samples)-1]
	middle := samples[0].time.Add(end.time.Sub(samples[0].time) / 2)
	halfStart := 0
	for samples[halfStart+1].time.Before(middle) {
		halfStart++
	}
	result.Speed = min(speedBetween(samples[halfStart], end, 0), options.Target)
	return result, nil
}

func speedBetween(from bandwidthSample, to bandwidthSample, minDuration time.Duration) uint64 {
	duration := max(to.time.Sub(from.time), minDuration)
	if duration <= 0 {
		return 0
	}
	return uint64(float64(to.total-from.total) / duration.Seconds())
}
