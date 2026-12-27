package group

import (
	"context"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/pause"

	"github.com/stretchr/testify/require"
)

// testFailed marks a failed test in a list of delays.
const testFailed = -1

func newSamples(delays ...int) []urltest.Sample {
	samples := make([]urltest.Sample, 0, len(delays))
	for _, delay := range delays {
		if delay == testFailed {
			samples = append(samples, urltest.Sample{Failed: true})
		} else {
			samples = append(samples, urltest.Sample{Delay: uint16(delay)})
		}
	}
	return samples
}

// storeRound stores the results of one group test.
func storeRound(history *urltest.HistoryStorage, testedAt time.Time, delays map[string]int) {
	stored := make(map[string]*adapter.URLTestHistory)
	var deleted []string
	for tag, delay := range delays {
		if delay == testFailed {
			deleted = append(deleted, tag)
		} else {
			stored[tag] = &adapter.URLTestHistory{Time: testedAt, Delay: uint16(delay)}
		}
	}
	history.UpdateURLTestHistory(testedAt, stored, deleted)
}

func TestJitterScore(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		samples  []urltest.Sample
		factor   float64
		expected float64
	}{
		{"no samples", nil, 1, 60},
		{"single sample", newSamples(100), 1, 150},
		{"steady", newSamples(100, 100, 100), 1, 100},
		{"even count", newSamples(100, 120), 1, 120},
		{"one spike", newSamples(100, 100, 100, 100, 100, 100, 100, 100, 100, 350), 1, 125},
		{"one failure", newSamples(100, 100, 100, 100, testFailed, 100, 100, 100, 100, 100), 1, 200},
		{"factor", newSamples(100, 100, 100, 100, testFailed, 100, 100, 100, 100, 100), 0.5, 150},
		{"only failures", newSamples(testFailed, testFailed, testFailed), 1, 40 + (3000+20)/4.0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			lastDelay := uint16(40)
			require.InDelta(t, test.expected, jitterScore(lastDelay, test.samples, test.factor), 0.001)
		})
	}
}

func TestURLTestJitterSelect(t *testing.T) {
	t.Parallel()
	rounds := []map[string]int{
		{"steady": 120, "jittery": 400},
		{"steady": 121, "jittery": 40},
		{"steady": 119, "jittery": 350},
		{"steady": 120, "jittery": 45},
		{"steady": 120, "jittery": 40},
	}
	for _, test := range []struct {
		name     string
		factor   float64
		expected string
	}{
		{"disabled", 0, "jittery"},
		{"enabled", 1, "steady"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			group := newPinTestURLTest(newFakeOutbound("jittery"), newFakeOutbound("steady")).group
			group.jitterFactor = test.factor
			for _, round := range rounds {
				storeRound(group.history, time.Now(), round)
			}
			for _, network := range []string{N.NetworkTCP, N.NetworkUDP} {
				selected, _ := group.Select(network)
				require.Equal(t, test.expected, selected.Tag())
			}
		})
	}
}

func TestURLTestJitterRemembersFailures(t *testing.T) {
	t.Parallel()
	group := newPinTestURLTest(newFakeOutbound("lossy"), newFakeOutbound("steady")).group
	group.jitterFactor = 1
	storeRound(group.history, time.Now(), map[string]int{"steady": 120, "lossy": 50})
	storeRound(group.history, time.Now(), map[string]int{"steady": 120, "lossy": testFailed})
	require.Nil(t, group.history.LoadURLTestHistory("lossy"), "a failed outbound must be unavailable at once")
	storeRound(group.history, time.Now(), map[string]int{"steady": 120, "lossy": 50})
	selected, _ := group.Select(N.NetworkTCP)
	require.Equal(t, "steady", selected.Tag(), "a failure must still count after the outbound recovered")

	group.history.DeleteURLTestHistory("steady")
	selected, _ = group.Select(N.NetworkTCP)
	require.Equal(t, "lossy", selected.Tag(), "good samples must not make an unavailable outbound selectable")
}

func TestURLTestSamplesRecorded(t *testing.T) {
	t.Parallel()
	available := newFakeOutbound("available")
	unavailable := newFakeOutbound("unavailable")
	unavailable.unavailable = true
	group := newPinTestURLTest(available, unavailable).group
	group.CheckOutbounds(context.Background(), true)
	samples := group.history.LoadURLTestSamples("available", time.Time{})
	require.Len(t, samples, 1)
	require.False(t, samples[0].Failed)
	samples = group.history.LoadURLTestSamples("unavailable", time.Time{})
	require.Len(t, samples, 1)
	require.True(t, samples[0].Failed)

	available.unavailable = true
	group.CheckOutbounds(context.Background(), true)
	require.Len(t, group.history.LoadURLTestSamples("available", time.Time{}), 1, "a test that nothing passed must be ignored")
	require.Len(t, group.history.LoadURLTestSamples("unavailable", time.Time{}), 1, "a test that nothing passed must be ignored")

	for delay := range urltest.MaxSamples + 5 {
		storeRound(group.history, time.Now(), map[string]int{"available": delay})
	}
	samples = group.history.LoadURLTestSamples("available", time.Time{})
	require.Len(t, samples, urltest.MaxSamples)
	require.EqualValues(t, 5, samples[0].Delay, "the oldest samples must be dropped first")
}

func TestURLTestStaleSamples(t *testing.T) {
	t.Parallel()
	urlTest := newPinTestURLTest(newFakeOutbound("detour"))
	group := urlTest.group
	group.jitterFactor = 1
	pauseManager := service.FromContext[pause.Manager](pause.WithDefaultManager(context.Background()))
	group.pause = pauseManager
	score := func() float64 {
		return group.score("detour", group.history.LoadURLTestHistory("detour"))
	}

	storeRound(group.history, time.Now().Add(-sampleExpireIntervals*group.interval-time.Second), map[string]int{"detour": 900})
	storeRound(group.history, time.Now().Add(-time.Second), map[string]int{"detour": 100})
	storeRound(group.history, time.Now().Add(-time.Second), map[string]int{"detour": 100})
	require.EqualValues(t, 100, score(), "expired samples must be ignored")

	// While paused, no test is started, but the old samples must be dropped anyway.
	pauseManager.DevicePause()
	urlTest.InterfaceUpdated(context.Background())
	storeRound(group.history, time.Now().Add(time.Second), map[string]int{"detour": 40})
	require.EqualValues(t, 60, score(), "samples from before a network change must be ignored")
}

func TestURLTestNegativeJitterFactor(t *testing.T) {
	t.Parallel()
	_, err := NewURLTest(context.Background(), nil, log.NewNOPFactory().Logger(), C.TypeURLTest, option.URLTestOutboundOptions{
		Outbounds:    []string{"detour"},
		JitterFactor: -1,
	})
	require.Error(t, err)
}
