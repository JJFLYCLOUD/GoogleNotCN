# GoogleNotCN

用 Go 重写的 Google IP 区域画像纠偏工具，思路来自
[alexliyu7352/google_ip](https://github.com/alexliyu7352/google_ip)，
区域、词库等数据来自
[hotyue/IP-Sentinel](https://github.com/hotyue/IP-Sentinel/tree/main/data)。

- 单个静态二进制 `GoogleNotCN`，纯 Go，无 CGO，不依赖 Python、curl 或任何外部命令
- 数据目录固定为 `/opt/GoogleNotCN`
- 二进制不内嵌任何数据；本地数据缺失时可按参数在线只获取所需区域
- 服务以前台方式常驻，由 systemd / OpenRC 托管，不需要 cron 或 timer
- 启动或重启后立即执行一轮纠偏，不等待也不施加随机错峰；之后从首轮开始时间起每隔约 1 小时触发一轮，开始前随机等待 0–180 秒错峰
- 支持只纠偏 IPv4、只纠偏 IPv6，或两者分别纠偏
- 省略 `--regions` 时按公网 IPv4 自动判定目标；IPv6 跟随 IPv4 的目标，不单独定位
- 省略 `--ip-version` 默认 `both`；省略 `--interface` 跟随系统默认路由
- 指定 `--interface` 时强制绑定出口网卡
- 每天最多自动检查一次上游数据更新，手动 `sync` 可随时同步
- 每个 IP 默认维护 5 台虚拟设备（`--devices` 可设 1–8），每台设备独立 Cookie、独立客户端并复用会话
- 每轮按目标当地时间分配动作预算（最长 50 分钟），动作包含搜索、News、Maps、YouTube 的短链路
- 浏览器指纹更新为当前支持的 Chrome 154、Firefox 148、iOS Safari 26、macOS Safari 27.2
- 无后台 `daemon` 参数、无三核自检 `probe`、无自动降频跳过

> 这是辅助手段，不保证 Google 一定在多少天内改判。部署前建议先向
> [Google 官方 IP 更正表单](https://support.google.com/websearch/workflow/9308722)
> 提交正确的 IP 和国家；两者可以并行。

## 构建

要求 Go 1.27+（上游指纹库 tls-client 的当前版本要求 Go 1.27），Linux 为主要运行平台。

```bash
make build
# 产物: bin/GoogleNotCN
```

或手动构建：

```bash
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X googlenotcn/internal/cli.Version=$(date +%Y%m%d)" \
  -o bin/GoogleNotCN ./cmd/GoogleNotCN
```

交叉编译：

```bash
make build-linux-amd64
make build-linux-arm64
```

也可以在 GitHub Actions 页面手动触发 `Build GoogleNotCN` 工作流，输入版本号后
自动编译 `linux-amd64` 和 `linux-arm64` 两个静态二进制；产物上传到本次运行的
Artifacts，并自动创建同名标签的 GitHub Release，将两个二进制作为 Release 附件发布。

检查产物是否为静态二进制：

```bash
file bin/GoogleNotCN
ldd bin/GoogleNotCN || true   # 正常应显示 not a dynamic executable
```

## 安装

### 一键安装脚本

仓库根目录提供 `install.sh`，自动下载本项目最新 GitHub Release 的对应架构二进制，
安装到 `/usr/sbin/GoogleNotCN`，并自动识别 systemd / OpenRC 写入服务配置后启用启动：

```bash
sudo bash install.sh
```

也可以直接远程执行：

```bash
sudo bash <(curl -k https://raw.githubusercontent.com/GouGoGoal/GoogleNotCN/main/install.sh)
```

- systemd：写入 `/etc/systemd/system/GoogleNotCN.service`，执行 `systemctl enable GoogleNotCN --now`
- OpenRC：写入 `/etc/init.d/GoogleNotCN`，执行 `rc-update add GoogleNotCN default` 和 `rc-service GoogleNotCN start`

### 手动安装

```bash
sudo install -Dm755 bin/GoogleNotCN /usr/local/bin/GoogleNotCN

# 初始化固定数据目录（也可以之后执行 GoogleNotCN sync 从上游获取）
sudo install -d /opt/GoogleNotCN
sudo cp -a data/. /opt/GoogleNotCN/
```

`data/` 是 IP-Sentinel `data/` 的本地快照，仅用于初始化部署或离线安装。
程序的运行时数据目录固定为 `/opt/GoogleNotCN`，不能在命令行改到其他路径：

```text
/opt/GoogleNotCN/
├── map.json
├── regions/
└── keywords/
```

`/opt/GoogleNotCN` 必须可写，因为在线按需获取和每日同步都会更新它。
程序二进制、状态、Cookie 和日志都不放在这个目录里。

## 使用

```bash
# 自动定位：按公网 IPv4 判定目标，IPv6 跟随同一目标；省略 --interface 走默认路由
GoogleNotCN run

# 自动定位并绑定网卡（自动模式要求该网卡拥有 IPv4 地址）
GoogleNotCN run --interface="eth0"

# 手动指定该 IP 的虚拟设备数量（1–8，默认 5）
GoogleNotCN run --devices=7

# 显式指定区域，IPv4/IPv6 都使用该目标
GoogleNotCN run --regions="JP/Osaka" --ip-version="both" --interface="eth0"

# 手动只执行一轮（不带 --once 时为前台常驻服务）
GoogleNotCN run --once
GoogleNotCN run --once --regions="JP/Osaka" --ip-version="ipv4"

# 立即检查并同步上游完整 data/
GoogleNotCN sync
GoogleNotCN sync --force          # 即使上游提交未变也重新下载

# 查看可用区域（必要时自动在线获取 map.json）
GoogleNotCN regions
GoogleNotCN regions --json

# 检查出口 IP 和实际 TLS 指纹（手工诊断，不是自动服务）
GoogleNotCN fingerprint --ip-version="ipv4"

GoogleNotCN version
```

### 参数

| 参数 | 说明 |
| --- | --- |
| `--regions=JP/Osaka` | 可选，显式目标区域，也接受 `--region`，每次只能一个；省略时按公网 IPv4 自动定位 |
| `--ip-version=both` | `ipv4`、`ipv6` 或 `both`，默认 `both` |
| `--interface=eth0` | 可选，所有出站连接强制绑定该网卡；省略时跟随系统默认路由 |
| `--state-dir=/var/lib/GoogleNotCN` | 状态目录，默认 `~/.google-not-cn` |
| `--once` | `run` 立即执行一轮后退出 |
| `--actions=N` | 每轮动作数上限；省略时按目标当地时间自动分配（约 2–20 个），每轮最长 50 分钟 |
| `--devices=N` | 该出口 IP 的虚拟设备数量，默认 5，范围 1–8 |
| `--fast` | 测试用短停留，只允许和 `--once` 一起用 |
| `--dry-run` | 只打印计划动作，不发送养护请求，不保存 Cookie |
| `--force` | `sync` 时忽略上游提交未变化，强制重新下载 |

区域格式：

- `JP/Osaka`：国家和城市唯一时使用；
- `US/CA/Fremont`：不同州存在同名城市时使用 `国家/州/城市`，州和城市 ID 来自上游 `map.json`；
- 兼容旧写法 `JP-Osaka`。

`regions` 命令会列出不产生歧义的引用形式。

### 自动定位（省略 `--regions`）

- 每轮只使用**公网 IPv4** 判定目标；IPv6 跟随 IPv4 得到的目标，不单独查询位置。
- `--ip-version=ipv6` 且未给 `--regions` 时，IPv4 只用于位置判定，养护请求仍只走 IPv6。
- 没有可用的公网 IPv4 时自动定位失败并报错，不会让 IPv6 自行猜测；此时应显式给 `--regions`。
- 位置查询依次尝试无需密钥的 HTTPS 服务：`api.ip.sb/geoip`、`ipwho.is`、`get.geojs.io`；校验返回 IP、国家代码和坐标。
- 国家在 IP-Sentinel 位置库内：选择该国距离定位坐标最近的城市，使用该城市的坐标、`hl`、`gl` 和种子词库。
- 国家不在位置库内：使用定位返回的经纬度作为锚点，`gl` 为该国家代码，`hl` 按代码内维护的 ISO 国家代码到 Google 界面语言映射，`Ref` 记为 `AUTO-<国家代码>`；没有种子词库，关键词只来自对应 `geo` 的 Google Trends。Trends 也不可用时该轮报错，不借用其他国家语言的关键词。
- Maps 动作只在当前语言有本地设施词模板时使用模板；其他语言使用 Trends 关键词。
- 自动目标按公网 IPv4 缓存在状态目录 `auto_targets.json` 中 24 小时，IPv6 共用同一目标；同一 IP 缓存过期后刷新失败时沿用旧记录并告警；新 IP 查询失败则报错。
- `--dry-run` 在自动模式下仍会执行公网 IPv4 检测、位置查询和词库获取，但不发送养护动作、不保存 Cookie。

### IPv4 / IPv6

- `--ip-version=ipv4`：只用 IPv4，不可用则失败；
- `--ip-version=ipv6`：只用 IPv6，不可用则失败；
- `--ip-version=both`（默认）：IPv4、IPv6 各自独立完成一轮，分别使用自己的出口 IP、人设池、虚拟住址固定种子、Cookie 和进程锁；每轮开始前会对每个协议族做一次 TCP 可达性检查，不可达的族告警跳过，全部不可达才失败。
- 自动模式下，两个协议族共用由公网 IPv4 判定的同一个目标区域；IPv6 仍检测自己的 IPv6 出口 IP，用于自身的人设、住址种子和 Cookie。
- 自动模式要求公网 IPv4 可用：IPv4 定位失败时本轮两个协议族都不执行；IPv4 定位成功但 IPv6 不可达时只跳过 IPv6。

服务启动或重启后的首轮立即执行，不等待也不施加随机错峰。之后每隔约 1 小时执行一轮，每轮开始前随机等待 0–180 秒。`both` 会在同一轮中顺序完成 IPv4、IPv6；一轮用时超过一小时时，错过的槽位不补跑。

### 网卡绑定与默认路由

不指定 `--interface` 时不做任何绑定，IPv4 定位、IPv4 养护走系统默认 IPv4 路由，IPv6 养护走系统默认 IPv6 路由。

指定 `--interface` 后，以下全部请求都经过该网卡：

- 自动定位的公网 IPv4 检测和位置查询；
- Google 养护动作、热搜词、出口 IP 查询；
- 缺失区域文件的在线获取和上游数据同步。

Linux 下通过 `SO_BINDTODEVICE` 绑定网卡，并按 `ipv4`/`ipv6` 使用对应地址族。
绑定失败或权限不足会明确报错，不会静默退回默认路由。
`SO_BINDTODEVICE` 通常需要 root 或 `CAP_NET_RAW`。

自动模式下，即使 `--ip-version=ipv6`，网卡也必须拥有 IPv4 地址用于位置判定；不满足时会在启动前报错并提示改用 `--regions`。显式 `--regions` 的 IPv6 模式不要求网卡有 IPv4。

运行前可用下面的命令确认网卡拥有对应协议的地址：

```bash
ip -br addr show eth0
```

## 运行机制

每一轮先确定本轮目标，再逐协议族养护：

0. 显式 `--regions` 直接解析该区域；省略时检测公网 IPv4 并定位，得到一个两族共用的目标（自动判定缓存 24 小时）；
1. 对每个执行的协议族，查询其自身出口 IP（自动模式下 IPv4 复用定位时已取得的 IP，IPv6 仍检测自己的 IPv6）；
2. 按出口 IP 从固定设备池（默认 5 台，`--devices` 可调）按权重抽 1 台设备；设备档位与 UA、浏览器请求头、TLS/HTTP2 指纹保持同版本；
3. 每台设备拥有独立的 Cookie 文件和独立浏览器客户端；同一设备和出口 IP 在进程内复用客户端与连接，最多保留 24 个，超出后淘汰最久未用并关闭；
4. 按出口 IP 和目标区域固定一个虚拟住址（锚点 ±1.3km 内），每次动作再抖动约 ±11m；
5. 加载词库：位置库内城市使用种子词库与当天热搜词合并去重，最多 100 条，缓存 24 小时；自动生成的国家没有种子词库，只使用对应 `geo` 的 Google Trends；
6. 根据目标经度估算当地时间，按当地时间决定本轮计划动作数和最长执行窗口（50 分钟以内）；到达时间预算立即结束本轮，不进入下一轮；
7. 执行动作，每个动作之间停留 45–75 秒，动作包含：
   - **Google 搜索**：搜索建议 → 搜索结果 → 有可解析的本地结果时点击进入 → 停留；
   - **Google News**：本地新闻首页 → 本地 `ceid` 的 News RSS → 打开本地文章 → 停留；
   - **Google Maps**：目标坐标地图视口 → 本地设施搜索 → 有地点链接时打开地点页 → 停留；
   - **YouTube**：本地化首页 → 本地化搜索 → 打开视频观看页 → 停留；
   - **Google 生态页**；
   - **平台连通性探针**；
8. 70% 概率为同类后续动作带上一次成功 URL 作为 `Referer`；
9. 每一步后原子保存该设备对应的 Cookie Jar。

自动预算按目标当地时间大致分为：凌晨 2–4 个动作、早晨 6–10 个、上午 10–16 个、白天 12–18 个、晚间 12–20 个、23 点 5–8 个。实际动作数在范围内随机，并受 50 分钟窗口限制。`--actions=N` 可显式指定目标动作数，窗口仍生效。页面是纯 JS 渲染或结构变化导致无法提取后续链接时，后续步骤会跳过，不影响主请求结果。

### 每小时调度

`run` 常驻模式：

- 启动或重启后立即执行一轮纠偏，不等待、不施加 0–180 秒错峰；
- 之后以启动轮次的开始时间为基准，每隔约 1 小时触发一轮；
- 每轮触发后随机等待 0–180 秒再开始；
- 两个协议族按 `ipv4`、`ipv6` 顺序执行；
- 下一轮仍按 1 小时步进，不累计上一轮耗时；一轮用时超过一小时时，错过的槽位直接跳过不补跑；
- 收到 `SIGINT`/`SIGTERM` 时停止等待、保存 Cookie 并退出。

`--once` 立即执行一轮，不等待、不施加 0–180 秒错峰，也不进入循环。

### 数据在线获取与同步

按 `--regions` 解析时：

1. 优先读取 `/opt/GoogleNotCN` 中的本地数据；
2. 本地缺少目标区域、本地文件无法解析，或 `map.json` 中不存在该区域时，从本项目 `JJFLYCLOUD/GoogleNotCN` 的 `data/` 目录在线获取 `map.json`、对应城市 JSON 和对应国家词库文件；
3. 获取成功且目录可写时写回 `/opt/GoogleNotCN`；目录不可写时本次使用内存中的数据并告警；
4. 本地已有可用副本时不会因上游暂时不可达而失败；每日完整同步失败时保留旧数据并告警。

自动定位选择位置库内城市时，也按同一规则读取或在线获取该城市的配置文件。

完整同步：

- 检查本项目 `JJFLYCLOUD/GoogleNotCN` 的 `main` 最新提交（该仓库的 `data/` 由 GitHub Actions 每日从 `hotyue/IP-Sentinel` 同步）；
- 提交未变时跳过下载；
- 提交变化时下载该提交的源码归档，只提取其中的 `data/` 目录；
- 校验 `map.json`、`regions/`、`keywords/` 后，在 `/opt` 下的临时目录就绪后原子替换 `/opt/GoogleNotCN`；
- 拒绝绝对路径、`..`、符号链接和硬链接，限制解压体积和条目数；
- 失败时保留旧数据。

`run` 常驻服务每天最多自动检查一次上游，首次启动时如果从未同步会立即检查；
`sync` 命令随时可以手动执行。在线按需获取区域不等待每日同步周期。

## systemd

`install.sh` 会自动写入 `/etc/systemd/system/GoogleNotCN.service`：

```ini
[Unit]
After=rc-local.service
[Service]
Type=simple
ExecStart=/usr/sbin/GoogleNotCN  run
Restart=always
LimitNOFILE=51200
StartLimitBurst=0
RestartSec=10
[Install]
WantedBy=multi-user.target
```

并执行：

```bash
sudo systemctl daemon-reload
sudo systemctl enable GoogleNotCN --now
sudo journalctl -u GoogleNotCN -f
```

## OpenRC

`install.sh` 会自动写入 `/etc/init.d/GoogleNotCN`：

```sh
#!/sbin/openrc-run

name="GoogleNotCN"
command="/usr/sbin/GoogleNotCN"
command_args="run"

command_user="root:root"
supervisor="supervise-daemon"
rc_ulimit="-n 65535"
retry="SIGTERM/5/SIGKILL/5"
respawn_delay="5"
respawn_max="0"

depend() {
    after net dns
    use net
}

start_pre() {
    pkill -9 -f "${command}.*${command_args}" >/dev/null 2>&1 || true
}

stop_post() {
    pkill -9 -f "${command}.*${command_args}" >/dev/null 2>&1 || true
}
```

并执行：

```bash
sudo rc-update add GoogleNotCN default
sudo rc-service GoogleNotCN start
```

## 状态目录

默认 `~/.google-not-cn/`，建议常驻服务使用 `--state-dir=/var/lib/GoogleNotCN`。
状态目录与数据目录分离，同步替换 `/opt/GoogleNotCN` 不影响状态。
程序日志只输出到前台标准输出，不写入状态目录；使用 systemd 时由 journald 收集，如需保存请自行重定向。

```text
~/.google-not-cn/
├── install_id.json            # 出口 IP 查询失败时用于保持住址稳定
├── sync_state.json            # 上次同步检查时间、成功时间、上游提交
├── auto_targets.json          # 按公网 IPv4 缓存的自动判定目标（24 小时）
├── service.lock               # 前台常驻服务单实例锁
├── round_4.lock / round_6.lock
├── cookies_<出口IP哈希>_<设备名>.json  # 每台设备独立的 Cookie Jar
└── keyword_trends_<geo>.json  # 24 小时热搜缓存
```

## 注意事项

1. 不要把正在纠偏的这条出口 IP 同时给真实位于中国的手机当 VPN/代理出口；手机 Google 服务的定位流量会持续污染该 IP，工具的低频信号压不过它。
2. 如果整个网段都有大量真实中文流量，单 IP 养护很难改变判定，建议更换 IP 或机房。
3. 本工具不模拟登录账号、不破解验证码，也不修改或伪造 Google 返回的数据。
4. 热搜来自 Google Trends RSS，搜索、News、Maps、YouTube 的后续链接来自对应页面的 HTML/JSON/XML；页面结构变化可能导致某类链路只完成主请求。失败会记录日志并继续本轮其他动作，全部主请求失败时本轮报错。
5. 使用本工具前请自行确认符合所在地法律及目标服务条款，风险自担。

## 开发与测试

```bash
go test ./...
go vet ./...
make check
```

测试不访问真实 Google 或公网 IP 定位服务：区域解析和最近城市选择使用仓库内 `data/`，位置服务、在线获取和同步使用本地 `httptest` 服务模拟，自动目标、词库、动作会话使用注入的假实现。实网诊断需手动执行 `GoogleNotCN fingerprint` 或 `GoogleNotCN run --once --dry-run`。

## 许可

项目代码与数据镜像按 AGPL-3.0 发布，见 [LICENSE](LICENSE) 和 [NOTICE](NOTICE)。
数据来源为 hotyue/IP-Sentinel 的 `data/`（AGPL-3.0）。
