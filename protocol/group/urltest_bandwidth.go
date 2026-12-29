package group

import (
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/networkquality"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/bufio"
	"github.com/sagernet/sing/common/byteformats"
	E "github.com/sagernet/sing/common/exceptions"
	F "github.com/sagernet/sing/common/format"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

const (
	defaultBandwidthReferenceSize = byteformats.MiByte
	defaultBandwidthExpire        = 3 * time.Hour
	defaultBandwidthSuspectAfter  = 5 * time.Second
	defaultBandwidthProbeTimeout  = 3 * time.Second
	defaultBandwidthPauseAfter    = 3
	defaultBandwidthPauseDuration = time.Hour
	maxBandwidthPauseDuration     = 8 * time.Hour

	// trafficWindow is the period over which the speed of real traffic is measured.
	trafficWindow = time.Second
	// trafficGap without data ends a period of steady traffic.
	trafficGap = 2 * trafficWindow
	// idleTrafficSpeed in bytes per second is not worth a probe, such as keep-alives and chats.
	idleTrafficSpeed = 8 * 1000

	bandwidthUsagePeriod = 24 * time.Hour
)

// bandwidthMonitor finds outbounds that are slower than the target speed.
//
// Real traffic can only pass an outbound: a low speed may be the fault of the other side. So when traffic
// through the selected outbound stays slow, a probe decides. Outbounds without a result are not penalized.
type bandwidthMonitor struct {
	logger        log.Logger
	group         *URLTestGroup
	target        uint64
	link          string
	referenceSize uint64
	expire        time.Duration
	suspectAfter  time.Duration
	probeTimeout  time.Duration
	probeMaxSize  uint64
	skipExpensive bool
	pauseAfter    int
	pauseDuration time.Duration

	access  sync.Mutex
	meters  map[string]*trafficMeter
	results map[string]bandwidthResult
	usage   []bandwidthUsage
	// epoch changes with the network, to drop the result of a probe that was running then.
	epoch   int
	probing bool
	// failures counts probes in a row that did not pass, pauses the pauses since the last pass.
	failures    int
	pauses      int
	pausedUntil time.Time
}

type bandwidthResult struct {
	time   time.Time
	passed bool
	speed  uint64
}

type bandwidthUsage struct {
	time time.Time
	size uint64
}

// trafficMeter measures the traffic received through one outbound.
type trafficMeter struct {
	detour adapter.Outbound
	total  atomic.Int64
	// The fields below are guarded by bandwidthMonitor.access.
	windowStart time.Time
	windowBytes int64
	steadySince time.Time
}

// newBandwidthMonitor returns nil if no target is set. A nil monitor does nothing.
func newBandwidthMonitor(logger log.Logger, options *option.URLTestBandwidthOptions) (*bandwidthMonitor, error) {
	if options == nil || options.Target.Value() == 0 {
		return nil, nil
	}
	if options.URL == "" {
		return nil, E.New("missing bandwidth.url")
	}
	link, err := url.Parse(options.URL)
	if err != nil {
		return nil, E.Cause(err, "parse bandwidth.url")
	}
	if link.Scheme != "http" && link.Scheme != "https" || link.Host == "" {
		return nil, E.New("invalid bandwidth.url: ", options.URL)
	}
	target := options.Target.Value()
	monitor := &bandwidthMonitor{
		logger:        logger,
		target:        target,
		link:          options.URL,
		referenceSize: options.ReferenceSize.Value(),
		expire:        time.Duration(options.Expire),
		suspectAfter:  time.Duration(options.SuspectAfter),
		probeTimeout:  time.Duration(options.ProbeTimeout),
		probeMaxSize:  options.ProbeMaxSize.Value(),
		skipExpensive: options.SkipExpensive,
		pauseAfter:    int(options.PauseAfter),
		pauseDuration: time.Duration(options.PauseDuration),
		meters:        make(map[string]*trafficMeter),
		results:       make(map[string]bandwidthResult),
	}
	if monitor.referenceSize == 0 {
		monitor.referenceSize = defaultBandwidthReferenceSize
	}
	if monitor.expire == 0 {
		monitor.expire = defaultBandwidthExpire
	}
	if monitor.suspectAfter == 0 {
		monitor.suspectAfter = defaultBandwidthSuspectAfter
	}
	if monitor.probeTimeout == 0 {
		monitor.probeTimeout = defaultBandwidthProbeTimeout
	}
	if monitor.probeMaxSize == 0 {
		// 1.2 seconds at the target speed
		monitor.probeMaxSize = target + target/5
	}
	if monitor.pauseAfter == 0 {
		monitor.pauseAfter = defaultBandwidthPauseAfter
	}
	if monitor.pauseDuration == 0 {
		monitor.pauseDuration = defaultBandwidthPauseDuration
	}
	if monitor.probeTimeout < 2*urltest.BandwidthWindow {
		return nil, E.New("bandwidth.probe_timeout must be at least ", 2*urltest.BandwidthWindow)
	}
	if float64(monitor.probeMaxSize) < float64(target)*urltest.BandwidthWindow.Seconds() {
		return nil, E.New("bandwidth.probe_max_size is too small to reach the target, it must be at least ", urltest.BandwidthWindow, " of data at that speed")
	}
	return monitor, nil
}

// counter returns the function to call with the size of data received through detour, or nil if it is not needed.
func (m *bandwidthMonitor) counter(detour adapter.Outbound) N.CountFunc {
	if m == nil {
		return nil
	}
	m.access.Lock()
	defer m.access.Unlock()
	meter, loaded := m.meters[detour.Tag()]
	if !loaded {
		meter = &trafficMeter{detour: detour}
		m.meters[detour.Tag()] = meter
	}
	return func(n int64) {
		m.countTraffic(meter, n)
	}
}

func (m *bandwidthMonitor) countTraffic(meter *trafficMeter, n int64) {
	meter.total.Add(n)
	now := time.Now()
	m.access.Lock()
	elapsed := now.Sub(meter.windowStart)
	if elapsed < trafficWindow {
		meter.windowBytes += n
		m.access.Unlock()
		return
	}
	speed := uint64(float64(meter.windowBytes) / elapsed.Seconds())
	// Data that was buffered while the receiver was not reading arrives at once,
	// so the first window of steady traffic does not show the speed of the outbound.
	isFirst := meter.windowStart.Equal(meter.steadySince)
	meter.windowStart = now
	meter.windowBytes = n
	if elapsed >= trafficGap || speed < idleTrafficSpeed {
		meter.steadySince = now
		m.access.Unlock()
		return
	}
	tag := meter.detour.Tag()
	result, loaded := m.loadResult(tag, now)
	if speed >= m.target && !isFirst {
		wasPaused := now.Before(m.pausedUntil)
		m.storePass(tag, bandwidthResult{time: now, passed: true, speed: speed})
		m.access.Unlock()
		if !loaded || !result.passed {
			m.logger.Info("bandwidth: ", tag, " passed by real traffic: ", formatSpeed(speed))
		}
		if wasPaused {
			m.logger.Info("bandwidth: probing resumed")
		}
		return
	}
	steady := now.Sub(meter.steadySince)
	// A failed outbound is probed again if it is still used, or used again after its penalty faded.
	suspected := !(loaded && result.passed) && steady >= m.suspectAfter && !m.probing && !now.Before(m.pausedUntil)
	m.access.Unlock()
	if suspected && m.canProbe(tag) {
		m.startProbe(meter, speed, steady)
	}
}

// loadResult must be called with access locked.
func (m *bandwidthMonitor) loadResult(tag string, now time.Time) (bandwidthResult, bool) {
	result, loaded := m.results[tag]
	return result, loaded && now.Sub(result.time) < m.expire
}

// storePass must be called with access locked.
func (m *bandwidthMonitor) storePass(tag string, result bandwidthResult) {
	m.results[tag] = result
	m.failures = 0
	m.pauses = 0
	m.pausedUntil = time.Time{}
}

// canProbe reports whether a probe of the outbound is allowed and could change the selection.
func (m *bandwidthMonitor) canProbe(tag string) bool {
	g := m.group
	if g.closed.Load() || len(g.outbounds) < 2 || g.pinned.Load() != nil {
		return false
	}
	if g.pause.IsDevicePaused() || g.pause.IsNetworkPaused() {
		return false
	}
	selectedOutboundTCP := g.selectedOutboundTCP.Load()
	selectedOutboundUDP := g.selectedOutboundUDP.Load()
	if !(selectedOutboundTCP != nil && RealTag(selectedOutboundTCP, N.NetworkTCP) == tag) &&
		!(selectedOutboundUDP != nil && RealTag(selectedOutboundUDP, N.NetworkUDP) == tag) {
		return false
	}
	if m.skipExpensive {
		networkManager := service.FromContext[adapter.NetworkManager](g.ctx)
		if networkManager != nil {
			networkInterface := networkManager.DefaultNetworkInterface()
			if networkInterface != nil && networkInterface.Expensive {
				return false
			}
		}
	}
	return true
}

func (m *bandwidthMonitor) startProbe(meter *trafficMeter, speed uint64, steady time.Duration) {
	m.access.Lock()
	if m.probing {
		m.access.Unlock()
		return
	}
	m.probing = true
	epoch := m.epoch
	m.access.Unlock()
	m.logger.Info("bandwidth: probing ", meter.detour.Tag(), ": real traffic at ", formatSpeed(speed), " for ", steady.Round(time.Second))
	go m.probe(meter, epoch)
}

func (m *bandwidthMonitor) probe(meter *trafficMeter, epoch int) {
	tag := meter.detour.Tag()
	startedAt := time.Now()
	probeResult, err := urltest.ProbeBandwidth(m.group.ctx, meter.detour, urltest.BandwidthProbeOptions{
		Link:         m.link,
		Target:       m.target,
		MaxSize:      m.probeMaxSize,
		Timeout:      m.probeTimeout,
		OtherTraffic: meter.total.Load,
	})
	now := time.Now()
	var (
		message string
		failed  bool
		pause   time.Duration
	)
	m.access.Lock()
	m.probing = false
	// The next probe needs new evidence.
	meter.steadySince = now
	meter.windowStart = now
	meter.windowBytes = 0
	m.usage = append(m.usage, bandwidthUsage{now, probeResult.Used})
	usageText := m.formatUsage(now)
	switch {
	case m.epoch != epoch:
		message = " ignored: network changed"
	case err != nil:
		message = " has no result: " + err.Error()
		pause = m.countFailure(now)
	case probeResult.Passed:
		message = " passed: " + formatSpeed(probeResult.Speed)
		m.storePass(tag, bandwidthResult{time: now, passed: true, speed: probeResult.Speed})
	case m.results[tag].passed && m.results[tag].time.After(startedAt):
		message = " ignored: passed by real traffic"
	default:
		failed = true
		result := bandwidthResult{time: now, speed: probeResult.Speed}
		m.results[tag] = result
		message = " failed: " + formatSpeed(result.speed) + " of " + formatSpeed(m.target) + ", penalty " + F.ToString(int64(m.resultPenalty(result)), "ms")
		pause = m.countFailure(now)
	}
	failures := m.failures
	m.access.Unlock()
	m.logger.Info("bandwidth: probe of ", tag, message, ", used ", byteformats.FormatBytes(probeResult.Used), " (", usageText, ")")
	if pause > 0 {
		m.logger.Info("bandwidth: probing paused for ", pause, ": ", failures, " probes in a row did not pass")
	}
	if failed && !m.group.closed.Load() && m.group.performUpdateCheck() {
		m.group.history.NotifyUpdated()
	}
}

// countFailure returns the length of the pause it started, if any. It must be called with access locked.
func (m *bandwidthMonitor) countFailure(now time.Time) time.Duration {
	m.failures++
	if m.failures < m.pauseAfter {
		return 0
	}
	pause := m.pauseDuration
	for range m.pauses {
		if pause >= maxBandwidthPauseDuration {
			break
		}
		pause = min(2*pause, maxBandwidthPauseDuration)
	}
	m.pauses++
	m.pausedUntil = now.Add(pause)
	return pause
}

// formatUsage must be called with access locked.
func (m *bandwidthMonitor) formatUsage(now time.Time) string {
	m.usage = common.Filter(m.usage, func(it bandwidthUsage) bool {
		return now.Sub(it.time) < bandwidthUsagePeriod
	})
	var size uint64
	for _, usage := range m.usage {
		size += usage.size
	}
	return F.ToString("last 24 hours: ", len(m.usage), " probes, ", byteformats.FormatBytes(size))
}

// penalty returns the value in milliseconds to add to the score of an outbound.
// It fades to 0 until the result expires, so that the outbound gets another chance.
func (m *bandwidthMonitor) penalty(tag string) float64 {
	if m == nil {
		return 0
	}
	m.access.Lock()
	defer m.access.Unlock()
	now := time.Now()
	result, loaded := m.loadResult(tag, now)
	if !loaded || result.passed {
		return 0
	}
	return m.resultPenalty(result) * (1 - float64(now.Sub(result.time))/float64(m.expire))
}

// resultPenalty is the extra time to download referenceSize, compared with the target speed.
func (m *bandwidthMonitor) resultPenalty(result bandwidthResult) float64 {
	speed := max(float64(result.speed), float64(m.target)/100)
	return float64(m.referenceSize) * 1000 * (1/speed - 1/float64(m.target))
}

// reset forgets everything learned about the previous network.
func (m *bandwidthMonitor) reset() {
	if m == nil {
		return
	}
	m.access.Lock()
	defer m.access.Unlock()
	m.epoch++
	clear(m.results)
	for _, meter := range m.meters {
		meter.windowStart = time.Time{}
		meter.windowBytes = 0
	}
	m.failures = 0
	m.pauses = 0
	m.pausedUntil = time.Time{}
}

// realOutbound is like RealTag, but returns the outbound.
func realOutbound(detour adapter.Outbound, network string) adapter.Outbound {
	for {
		group, isGroup := detour.(adapter.OutboundGroup)
		if !isGroup {
			return detour
		}
		detour = group.Selected(network)
		if detour == nil {
			return nil
		}
	}
}

func formatSpeed(bytesPerSecond uint64) string {
	return networkquality.FormatBitrate(int64(bytesPerSecond) * 8)
}

// countDownload counts connections that are dialed through the group itself, such as from a detour.
func (g *URLTestGroup) countDownload(conn net.Conn, detour adapter.Outbound, network string) net.Conn {
	if g.bandwidth == nil {
		return conn
	}
	detour = realOutbound(detour, N.NetworkName(network))
	if detour == nil {
		return conn
	}
	return bufio.NewCounterConn(conn, []N.CountFunc{g.bandwidth.counter(detour)}, nil)
}
