### 结构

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
  "tolerance": 50,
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

### 字段

#### outbounds

==必填==

用于测试的出站标签列表。

#### url

用于测试的链接。默认使用 `https://www.gstatic.com/generate_204`。

#### interval

测试间隔。 默认使用 `3m`。

#### tolerance

以毫秒为单位的测试容差。 默认使用 `50`。

#### idle_timeout

空闲超时。默认使用 `30m`。

#### interrupt_exist_connections

当选定的出站发生更改时，中断现有连接。

仅入站连接受此设置影响，内部连接将始终被中断。

#### max_successive_failures

发起额外测试前的最大连续失败次数。设置为`0`以禁用。

#### jitter_factor

选择最快的出站时，对不稳定出站的惩罚力度。设置为 `0` 则仅比较最近一次的延迟；如需考虑抖动，建议从 `1` 开始。

启用后，将根据最近最多 10 次测试计算得分并以此比较出站，`tolerance` 作用于得分：

```
延迟中位数 + jitter_factor * 与中位数的平均偏差
```

一次失败的测试计为 1000 毫秒的偏差，除非同时测试的所有出站都失败。网络变化之前的结果将被忽略。

值越大，越倾向于避开不稳定的出站，但持续的变慢需要经过多次测试才会被发现。缩短 `interval` 可以加快反应。不可用的出站仍会被立即替换。

客户端中显示的仍是最近一次的延迟，因此被选中的出站不一定是显示延迟最低的。

!!! warning ""

    测试结果在组之间共享。如果包含同一出站的多个组使用不同的 `url`，链接之间的延迟差异会被计为抖动。请在这些组中使用相同的 `url`。

#### bandwidth

避开低于目标速度的出站。

经过该组的下载会被实时计速。只要真实流量达到目标速度，出站即通过。如果选中出站的流量持续偏慢且近期没有通过，由于变慢的可能是对方服务器，将通过该出站下载一个小文件来判断。未通过的出站会在得分（延迟，或 `jitter_factor` 的计算结果）上加上惩罚。已通过的出站不受惩罚。

该组还会记住每个出站通过的频率，如果系统报告了连接类型，则按 Wi-Fi、蜂窝网络和其他连接分别记录。没有结果的出站如果以前经常未通过，会受到其通常惩罚的一部分。过去的结果每过一天权重减半，因此几天后该出站会再次获得机会。如果启用了缓存文件，这些记录会保存在其中。

仅测量下载。以原始数据包转发的连接（例如到 WireGuard 端点）不会被测量，将该组作为 `detour` 的出站或端点的大部分 UDP 流量也不会被测量。结果按组保存，并在网络变化时清除，但从蜂窝网络切换到蜂窝网络时除外。有出站被固定时不会进行探测。

探测会以 `info` 级别记录到日志，并附带最近 24 小时使用的流量。

#### bandwidth.target

足够快的速度，例如 `20 Mbps`。为空或 `0` 时禁用。

目标越高，每次探测使用的流量越多。单位与 [Hysteria](/zh/configuration/outbound/hysteria/#up-down) 相同。

#### bandwidth.url

==设置 `target` 时必填==

探测时下载的文件。文件必须大于 `probe_max_size`，且服务器必须快于目标速度。HTTP 错误不会被视为出站缓慢。

#### bandwidth.reference_size

惩罚的力度：与目标速度相比，下载该大小所需的额外时间。默认使用 `1 MB`。

目标为 `20 Mbps` 时，10 Mbps 的出站约为 420 毫秒，5 Mbps 的出站约为 1260 毫秒。

#### bandwidth.expire

结果的保留时间。默认使用 `3h`。

未通过的出站如果被选中且流量持续偏慢，会在此之前再次进行探测。

#### bandwidth.suspect_after

每次探测前，流量需要低于目标速度持续多久。默认使用 `5s`。

#### bandwidth.probe_timeout

单次探测的最长下载时间。最小为 `1s`，默认使用 `3s`。

#### bandwidth.probe_max_size

单次探测的最大下载大小。默认使用以目标速度下载 1.2 秒的数据量，`20 Mbps` 时为 `3 MB`。不能小于 1 秒的数据量。

达到目标速度后探测会提前结束。

#### bandwidth.skip_expensive

不在系统认为昂贵的网络（例如按流量计费或蜂窝网络）上进行探测。真实流量仍会被测量。

#### bandwidth.pause_after

连续多少次探测未通过后暂停探测，因为此时很可能是本地网络或 `url` 的问题。默认使用 `3`。

已有结果继续生效。在 `pause_duration` 之后、没有结果或未通过的出站达到目标速度时，或网络变化时（从蜂窝网络切换到蜂窝网络除外）恢复探测。

#### bandwidth.pause_duration

首次暂停的时长。每次暂停时长翻倍，最长 `8h`，直到有出站通过。默认使用 `1h`。

### 固定

可在运行时通过 Clash API（`PUT /proxies/{tag}`）或图形客户端选择出站来固定该出站。被固定的出站在通过 URL 测试时将代替最快的出站被使用，测试未通过时组将回退到最快的出站。选择时不可用的出站将被拒绝。

固定状态保存在缓存文件中，手动对该组进行 URL 测试或调用 `DELETE /proxies/{tag}` 将解除固定。在图形客户端中，被固定的组会在其类型旁显示 📌；当组因固定的出站不可用而回退时显示 📌⏳。
