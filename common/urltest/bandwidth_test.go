package urltest

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

const testMbps = 1000 * 1000 / 8

// fileServer dials connections to an HTTP server that sends a file at a limited speed.
type fileServer struct {
	status int
	size   int
	// speed returns the bytes per second at a time since the start of the download.
	speed func(elapsed time.Duration) int
}

func (s *fileServer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			return
		}
		fmt.Fprintf(server, "HTTP/1.1 %d %s\r\nContent-Length: %d\r\n\r\n", s.status, http.StatusText(s.status), s.size)
		const tick = 10 * time.Millisecond
		start := time.Now()
		for sent := 0; sent < s.size; {
			time.Sleep(tick)
			chunk := min(s.speed(time.Since(start))/100, s.size-sent)
			if chunk == 0 {
				if _, err = server.Write(nil); err != nil || time.Since(start) > time.Minute {
					return
				}
				continue
			}
			_, err = server.Write(make([]byte, chunk))
			if err != nil {
				return
			}
			sent += chunk
		}
	}()
	return client, nil
}

func (s *fileServer) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, os.ErrInvalid
}

func constantSpeed(speed int) func(time.Duration) int {
	return func(time.Duration) int { return speed }
}

func TestProbeBandwidth(t *testing.T) {
	t.Parallel()
	const target = 20 * testMbps
	for _, test := range []struct {
		name    string
		server  fileServer
		other   int
		passed  bool
		speed   float64
		maxUsed int
		err     string
	}{
		{
			name:   "fast",
			server: fileServer{speed: constantSpeed(500 * testMbps)},
			passed: true, speed: 20, maxUsed: 1_900_000,
		},
		{
			name:   "on target",
			server: fileServer{speed: constantSpeed(20 * testMbps)},
			passed: true, speed: 20, maxUsed: 1_300_000,
		},
		{
			name: "slow start",
			server: fileServer{speed: func(elapsed time.Duration) int {
				return min(int(elapsed.Seconds()*40*testMbps), 40*testMbps)
			}},
			passed: true, speed: 20, maxUsed: 2_000_000,
		},
		{
			name:   "near miss",
			server: fileServer{speed: constantSpeed(15 * testMbps)},
			speed:  15, maxUsed: 3_050_000,
		},
		{
			name:   "slow",
			server: fileServer{speed: constantSpeed(1 * testMbps)},
			speed:  1, maxUsed: 400_000,
		},
		{
			name: "stalls after a burst",
			server: fileServer{speed: func(elapsed time.Duration) int {
				if elapsed < 200*time.Millisecond {
					return 20 * testMbps
				}
				return 0
			}},
			speed: 0, maxUsed: 550_000,
		},
		{
			name:   "shares bandwidth with other traffic",
			server: fileServer{speed: constantSpeed(8 * testMbps)},
			other:  14 * testMbps,
			passed: true, speed: 20, maxUsed: 1_300_000,
		},
		{
			name:   "HTTP error",
			server: fileServer{status: http.StatusTooManyRequests, speed: constantSpeed(target)},
			err:    "429",
		},
		{
			name:   "small file",
			server: fileServer{size: 100_000, speed: constantSpeed(target)},
			err:    "file ended", maxUsed: 100_000,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// The server ends once it notices that the connection is closed.
				defer time.Sleep(time.Second)
				server := test.server
				if server.status == 0 {
					server.status = http.StatusOK
				}
				if server.size == 0 {
					server.size = 10_000_000
				}
				start := time.Now()
				var downloads atomic.Int64
				downloads.Store(1_000_000)
				if test.other > 0 {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					go func() {
						for ctx.Err() == nil {
							time.Sleep(10 * time.Millisecond)
							downloads.Add(int64(test.other / 100))
						}
					}()
				}
				result, err := ProbeBandwidth(t.Context(), &server, BandwidthProbeOptions{
					Link:      "http://example.com/file",
					Target:    target,
					MaxSize:   target * 6 / 5,
					Timeout:   3 * time.Second,
					Downloads: &downloads,
				})
				if test.other == 0 {
					require.EqualValues(t, 1_000_000+result.Used, downloads.Load(), "a probe must count its own data")
				}
				require.LessOrEqual(t, time.Since(start), 3*time.Second+100*time.Millisecond)
				require.LessOrEqual(t, result.Used, uint64(test.maxUsed))
				if test.err != "" {
					require.ErrorContains(t, err, test.err)
					return
				}
				require.NoError(t, err)
				require.Equal(t, test.passed, result.Passed)
				speed := float64(result.Speed) / testMbps
				if test.passed {
					require.GreaterOrEqual(t, speed, test.speed)
				} else {
					require.InDelta(t, test.speed, speed, 0.5)
				}
			})
		})
	}
}

func TestProbeBandwidthCanceled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		defer time.Sleep(time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := ProbeBandwidth(ctx, &fileServer{status: http.StatusOK, size: 10_000_000, speed: constantSpeed(testMbps)}, BandwidthProbeOptions{
			Link:    "http://example.com/file",
			Target:  20 * testMbps,
			MaxSize: 3_000_000,
			Timeout: 3 * time.Second,
		})
		require.Error(t, err, "a canceled probe must not have a verdict")
	})
}
