# 改对端网络之前

- **先确认还有第二条控制通道**（另一个网口的地址、WiFi、带外）。没有第二条路就不要动它的网络——否则只能等人到现场。这一条先于一切技术判断。
- **改之前的现状要现取**（`ip -br a`、`nmcli -f NAME,DEVICE,TYPE con show`、`bridge link`），别按记忆改。这台的现配在 `host.md`。

## NetworkManager / netplan 的实测机理（一台桥机器上做的，2026-11-01）

- `/etc/netplan/90-NM-*.yaml` 是 **NM 反写的镜像**：改 NM 就是改配置源，手改那份 yaml 会被 NM 覆盖。
- **建桥必须显式激活端口**：只 `nmcli con up br0` 会停在 `master waiting for slaves`，判据是 `bridge link | grep -c forwarding` 必须等于端口数。补 `nmcli con up <端口连接>` 才行。
- `bridge-slave` 连接**不接受 `ipv4.*`**（`无效或不允许的设置 "ipv4"`）——端口本来就不该带 IP。
- **同一个 /24 挂在两个口上 → 出接口选择不可控**，表现就是"连不上"。临时 `ip route add X/32 dev …` 会被 NM 重连冲掉；持久写法是改连接的 `ipv4.routes` 之类。
- **激活桥时 NM 会把桥的 IP 反写进端口的原连接** → 两个口同一个 IP、ARP 打架（症状：连上游都 ping 不通）。所以端口连接保持无 IP，旧连接要么删干净要么 `autoconnect no`。
- 装包前先确认真需要：对"手动地址"的机器，DHCP 永远不会被请求（装了即无用）；卸载时注意别把 NetworkManager 依赖的组件（如 `dnsmasq-base`）一起带走。
