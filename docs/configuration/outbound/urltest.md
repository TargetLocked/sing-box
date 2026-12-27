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
  "jitter_factor": 0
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

### Pinning

An outbound can be pinned at runtime by selecting it, through the Clash API (`PUT /proxies/{tag}`) or in the graphical clients. A pinned outbound is used in place of the fastest one for as long as it passes URL tests, and the group falls back to the fastest outbound while it doesn't. An outbound that is unavailable when selected is refused.

The pin is kept in the cache file, and is removed by a manual URL test of the group or by `DELETE /proxies/{tag}`. Pinned groups are shown with a 📌 next to their type in the graphical clients, or 📌⏳ while the group has fallen back from an unavailable pinned outbound.
