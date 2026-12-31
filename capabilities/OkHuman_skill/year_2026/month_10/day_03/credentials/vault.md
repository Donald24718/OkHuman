# vault：布局与建/加/改/删（命令形态都已用测试数据实测）

约定路径（跨机一致）：口令与密文放用户主目录下的 `.secrets/`，**必须在语料根之外**，否则会被同步带到副本树。这台的实际路径与"是否已建立"见本目录 `host.md`。

## 布局
```
<用户主目录>/.secrets/     chmod 700
  vault.gpg                 唯一密码载体（gpg AES256 对称加密）
  vault.key                 解锁口令文件，chmod 600，主人自己写；我不读其内容
  accounts.md               不含密码的清单（可选）
```

条目格式（一行一条，便于机器精确取字段）：
```
<键，小写短名>  user=<用户名>  pw=<密码>  scope=<范围>  note=<干什么用>
<另一个键>    user=<用户名>  pw=<密码>  note=<扫码登录态优先这类说明>
```

## 建立（主人在自己的终端做，口令不经过我）
```bash
mkdir -m 700 -p ~/.secrets
nano ~/.secrets/accounts.txt                       # 按上面格式写条目
umask 077; printf '%s' '你的口令' > ~/.secrets/vault.key
gpg --batch --yes --symmetric --cipher-algo AES256 \
    --pinentry-mode loopback --passphrase-file ~/.secrets/vault.key \
    -o ~/.secrets/vault.gpg ~/.secrets/accounts.txt
shred -u ~/.secrets/accounts.txt                   # 明文销毁
```

## 加 / 改 / 删条目
```bash
gpg --batch -q --decrypt --pinentry-mode loopback --passphrase-file ~/.secrets/vault.key \
    ~/.secrets/vault.gpg > /tmp/vault.edit && chmod 600 /tmp/vault.edit
nano /tmp/vault.edit
gpg --batch --yes --symmetric --cipher-algo AES256 --pinentry-mode loopback \
    --passphrase-file ~/.secrets/vault.key -o ~/.secrets/vault.gpg /tmp/vault.edit
shred -u /tmp/vault.edit
```

## 为什么必须带 `--pinentry-mode loopback` 与 `--passphrase-file`
见 `rules.md` 末节（无 tty 会永久挂住；agent 不缓存 loopback 口令）。这台装的是什么加解密工具、哪个没装 → `host.md`。
