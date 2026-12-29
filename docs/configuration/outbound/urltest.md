### Structure

```json
{
  "type": "urltest",
  "tag": "auto",
  
  "outbounds": [
    "proxy-a",
    "proxy-b",
    "proxy-c"
  ],
  "url": "",
  "interval": "",
  "tolerance": 0,
  "idle_timeout": "",
  "interrupt_exist_connections": false,
  "max_successive_failures": 0,
  "jitter_factor": 0,
  "bandwidth": {
    "target": "20 Mbps",
    "url": "https://example.com/5MB.bin",
    "reference_size": "1 MB",
    "expire": "3h",
    "suspect_after": "5s",
    "probe_timeout": "3s",
    "probe_max_size": "3 MB",
    "skip_expensive": false,
    "pause_after": 3,
    "pause_duration": "1h"
  }
}
```

### Fields

#### outbounds

==Required==

List of outbound tags to test.

#### url

The URL to test. `https://www.gstatic.com/generate_204` will be used if empty.

#### interval

The test interval. `3m` will be used if empty.

#### tolerance

The test tolerance in milliseconds. `50` will be used if empty.

#### idle_timeout

The idle timeout. `30m` will be used if empty.

#### interrupt_exist_connections

Interrupt existing connections when the selected outbound has changed.

Only inbound connections are affected by this setting, internal connections will always be interrupted.

#### max_successive_failures

Max successive dial failures before an extra test is enforced. Set to `0` to disable.

#### jitter_factor

How much unstable outbounds are penalized when the fastest one is selected. Set to `0` to compare only the last delays, or start with `1` to count jitter.

When enabled, outbounds are compared by a score based on up to 10 recent tests, and `tolerance` applies to the scores:

```
median delay + jitter_factor * mean deviation from the median
```

A failed test counts as a deviation of 1000 ms, unless every outbound tested with it failed too. Results from before a network change are ignored.

A higher value avoids unstable outbounds more, but a lasting slowdown takes several tests to be noticed. Use a shorter `interval` to react faster. Unavailable outbounds are still replaced immediately.

The delays shown in clients are still the last ones, so the selected outbound may not be the one with the lowest delay.

!!! warning ""

    Test results are shared between groups. If groups that contain the same outbound use different `url` values, the difference between the URLs is counted as jitter. Use the same `url` in these groups.

#### bandwidth

Avoid outbounds that are slower than a target speed.

Downloads that go through the group are timed as they happen. An outbound passes once real traffic reaches the target. If traffic through the selected outbound stays slow and it has not passed recently, a small file is downloaded through it to decide, since the other side may be the slow one. An outbound that fails gets a penalty added to its score, which is its delay or the result of `jitter_factor`. Outbounds that pass are not penalized.

The group also remembers how often each outbound passed, separately for Wi-Fi, cellular and other connections if the system reports the type. An outbound without a result gets a part of its usual penalty if it often failed before. Past results count half as much after each day, so it gets another chance after some days. This is kept in the cache file, if enabled.

Only downloads are measured. Connections forwarded as raw packets, for example to a WireGuard endpoint, are not, and neither is most UDP traffic of outbounds or endpoints that use the group as their `detour`. Results are kept for each group, and are cleared when the network changes, except from one cellular network to another. Outbounds are not probed while one is pinned.

Probes are logged at the `info` level with the traffic they used in the last 24 hours.

#### bandwidth.target

The speed that is fast enough, such as `20 Mbps`. Disabled if empty or `0`.

A higher target uses more traffic for each probe. Units are the same as in [Hysteria](/configuration/outbound/hysteria/#up-down).

#### bandwidth.url

==Required if `target` is set==

The file to download in probes. It must be larger than `probe_max_size`, and the server must be faster than the target. An HTTP error is not counted as a slow outbound.

#### bandwidth.reference_size

How strong the penalty is: the extra time it takes to download this size, compared with the target speed. `1 MB` will be used if empty.

With a target of `20 Mbps`, that is about 420 ms for an outbound with 10 Mbps, or 1260 ms with 5 Mbps.

#### bandwidth.expire

How long results are kept. `3h` will be used if empty.

An outbound that failed is probed again before that if it is selected and its traffic stays slow.

#### bandwidth.suspect_after

How long traffic must stay below the target before each probe. `5s` will be used if empty.

#### bandwidth.probe_timeout

The maximum time a probe downloads for. At least `1s`, `3s` will be used if empty.

#### bandwidth.probe_max_size

The maximum size a probe downloads. 1.2 seconds of data at the target speed will be used if empty, which is `3 MB` for `20 Mbps`. It must be at least 1 second of data.

Probes end early once the target is reached.

#### bandwidth.skip_expensive

Do not probe on networks that the system considers expensive, such as metered or cellular ones. Real traffic is still measured.

#### bandwidth.pause_after

Pause probing after this many probes in a row that did not pass, since the local network or `url` is probably the problem then. `3` will be used if empty.

Existing results stay in use. Probing resumes after `pause_duration`, when an outbound that had no result or failed reaches the target, or when the network changes, except from one cellular network to another.

#### bandwidth.pause_duration

The length of the first pause. It doubles each time, up to `8h`, until an outbound passes. `1h` will be used if empty.

### Pinning

An outbound can be pinned at runtime by selecting it, through the Clash API (`PUT /proxies/{tag}`) or in the graphical clients. A pinned outbound is used in place of the fastest one for as long as it passes URL tests, and the group falls back to the fastest outbound while it doesn't. An outbound that is unavailable when selected is refused.

The pin is kept in the cache file, and is removed by a manual URL test of the group or by `DELETE /proxies/{tag}`. Pinned groups are shown with a 📌 next to their type in the graphical clients, or 📌⏳ while the group has fallen back from an unavailable pinned outbound.
