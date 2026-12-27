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
  "jitter_factor": 0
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

### 固定

可在运行时通过 Clash API（`PUT /proxies/{tag}`）或图形客户端选择出站来固定该出站。被固定的出站在通过 URL 测试时将代替最快的出站被使用，测试未通过时组将回退到最快的出站。选择时不可用的出站将被拒绝。

固定状态保存在缓存文件中，手动对该组进行 URL 测试或调用 `DELETE /proxies/{tag}` 将解除固定。在图形客户端中，被固定的组会在其类型旁显示 📌；当组因固定的出站不可用而回退时显示 📌⏳。
