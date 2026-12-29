package group

import (
	"math"
	"slices"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	N "github.com/sagernet/sing/common/network"
)

const (
	// failureDeviation is how far from the typical delay, in milliseconds, a failed test counts as.
	failureDeviation = 1000
	// sampleExpireIntervals is the age at which samples expire, in test intervals.
	sampleExpireIntervals = urltest.MaxSamples
)

// score returns the value in milliseconds by which available outbounds are compared, lower is better.
func (g *URLTestGroup) score(tag string, history *adapter.URLTestHistory) float64 {
	penalty := g.bandwidth.penalty(tag)
	if g.jitterFactor == 0 {
		return float64(history.Delay) + penalty
	}
	since := time.Now().Add(-sampleExpireIntervals * g.interval)
	if networkUpdated := g.networkUpdated.Load(); networkUpdated.After(since) {
		since = networkUpdated
	}
	return jitterScore(history.Delay, g.history.LoadURLTestSamples(tag, since), g.jitterFactor) + penalty
}

// jitterScore is the median delay plus the mean deviation from it, multiplied by factor.
// lastDelay is used when no sample has passed.
func jitterScore(lastDelay uint16, samples []urltest.Sample, factor float64) float64 {
	var (
		delays   []float64
		failures int
	)
	for _, sample := range samples {
		if sample.Failed {
			failures++
		} else {
			delays = append(delays, float64(sample.Delay))
		}
	}
	if len(delays) == 0 {
		delays = append(delays, float64(lastDelay))
	}
	slices.Sort(delays)
	middle := len(delays) / 2
	median := delays[middle]
	if len(delays)%2 == 0 {
		median = (delays[middle-1] + median) / 2
	}
	deviation := float64(failures) * failureDeviation
	if len(delays) == 1 {
		// A single delay shows no jitter. Assume some, or a barely tested outbound would beat a well-known one.
		deviation += median / 2
	} else {
		for _, delay := range delays {
			deviation += math.Abs(delay - median)
		}
	}
	return median + factor*deviation/float64(len(delays)+failures)
}

func (g *URLTestGroup) logScores() {
	if g.jitterFactor == 0 && g.bandwidth == nil {
		return
	}
	for _, detour := range g.outbounds {
		tag := RealTag(detour, N.NetworkTCP)
		history := g.history.LoadURLTestHistory(tag)
		if history == nil {
			continue
		}
		g.logger.Debug("outbound ", tag, " score: ", int64(g.score(tag, history)), ", last delay: ", history.Delay, "ms")
	}
}
