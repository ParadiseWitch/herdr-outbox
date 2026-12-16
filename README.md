# herdr-outbox

Herdr 和 Rex 的 Agent 消息发件箱：把要交给 Agent 的事先记下来，决定**什么时候、发给哪个面板、发什么**。

## 场景

**1. 忙完自动接下一条**
Agent 正在重构模块，你想起后面还要补单元测试、查缓存、修异常、跑全量测试。逐条记进发件箱，触发设为「完成后」——它一空闲，下一条自动送过去，不用盯着屏幕等。

**2. 定时发送**
想起明早要让 Agent 整理周报：现在把内容写好，定时 `09:30`（CLI `arm <id> 09:30` 或 TUI 里按 `t`），到点自动发。

**3. 峰谷计费错峰跑任务**
耗时的批处理任务不急着跑：白天先记进队列，定时到凌晨低峰时段发送，吃 Agent 的谷时价格。

**4. 先记着不发**
想法还不成熟，先存成草稿或收藏，随时改随时看，不占用发送节奏。

**5. 编辑好立即发**
消息写好了就到发的时候：TUI 里选中按 `s`，直接送进目标面板。

```
你 → herdr-outbox（排队 · 定时 · 完成检测） → herdr → Agent
```

## 功能

- **TUI 队列**：左侧消息列表、右侧详情、底部 herdr 实时状态，`?` 看快捷键
- **三种触发**：手动 / 代理完成后 / 定时；Server 常驻后台，TUI 关了照样调度
- **面板选择器**：按 `会话 › 工作区 › 标签 › 面板` 四级树从 herdr 实时拓扑挑目标，可预览面板内容，不用手抄 ID
- **SSH 远程机器**：`herdr machine add` 保存过的机器会作为顶层会话出现在同一棵树下，选它的面板、预览它的终端、等它的代理完成，都和本机会话一样
- **默认只看当前面板**：列表开在"你所在的那个面板"上，跟随 herdr 实时焦点；`x` 打开四级树固定多选，`c` 清除后显示所有会话的全部消息
- **文件存储**：每条消息一个 Markdown 文件，没有数据库，目录可直接进 git

## 安装

Linux / macOS：

```bash
curl -fsSL https://raw.githubusercontent.com/ParadiseWitch/herdr-outbox/main/install.sh | sh
```

Windows (PowerShell)：

```powershell
irm https://raw.githubusercontent.com/ParadiseWitch/herdr-outbox/main/install.ps1 | iex
```

或从源码：`git clone` 后 `make install`；卸载用 `uninstall.sh` / `make uninstall`。

## 上手

```bash
herdr-outbox          # 打开 TUI；服务没起会自动拉起
```

启动后直接打开发信箱。按 `1` 到 `5` 分别查看全部、草稿、队列、定时和已发送，也可用 `Tab` 切换。

发信箱列表默认显示**你所在的那个面板**的消息。在 pane 里打开时使用本 pane，在 popup 中使用当前焦点面板。`x` 固定多选，`c` 清除后显示全部会话。

新建的消息默认发给**跑着这个 TUI 的那个 pane**（`HERDR_PANE_ID`），它比"最后点在哪"更确定；popup 里没有这个身份，才落到实时焦点面板。要改就按 `p`。多个 herdr 会话同时运行时全部纳入：工作区和面板 id 是每个会话各自计数的，所以树、筛选和目标标签都带会话限定，跨会话的同名面板不会互相认错。

用 `herdr machine add <ssh-target>` 保存过的 SSH 机器也在同一棵树上：它作为顶层会话出现，行名是机器标签，下面照样是工作区 / 标签 / 面板，可以预览、可以作为「完成后」的目标。命令里也用这个标签寻址，`herdr-outbox target <id> 机器标签/w1:p3`；树里按 `y` 复制出来的就是这个形式。存储的目标记的是机器 id，改名不会让消息发给另一台恰好接手旧标签的机器。远程读取的代价是一次 SSH 往返，所以它不挡在本机面板前面：刚启动那一轮机器标"读取中"、本机各会话立刻显示，读到了再补进树；真读不到才标"读取失败"，那时指向它的消息保持等待而不是被判为失败。`panes`、`doctor` 这类一次性命令会把机器等齐，因为它们的全部内容就是这一份快照。

界面采用统一的灰阶与青色工作台：状态导航独占整行，宽窗口左右分栏，窄窗口上下分栏，过矮窗口优先显示完整消息列表；正文长行自动换行，操作提示集中在底栏。

常用路径：`n` 新建 → `s` 发送。消息没有目标或原目标已关闭时，`s` 会打开目标树，选好后再按 `s` 发送。用 `t` 改触发方式，`e` 编辑内容。编辑方式默认在 TUI 内，想用 `$EDITOR` 就 `herdr-outbox config editor external`。

内置编辑器里 `ctrl+v` 不只粘贴文本：从资源管理器复制的**文件**会插入它们各自的路径（不复制文件本身），截图或复制的**图片**会存到消息目录的 `attachments/` 并插入绝对路径 —— 发给代理的是文本，图片只能以「去哪儿打开它」的形式随行。选择用 `shift+方向`（或 `ctrl+空格` 设标记后移动），`alt+a` 全选，`ctrl+c` 复制选中内容，`esc` 取消选择。目标是 SSH 远程机器时会提示该路径在远端读不到。

想试 Vim 编辑方式，执行 `herdr-outbox config editor vim` 后重新打开 TUI。编辑区使用 [GoEditor](https://github.com/ionut-t/goeditor)，默认进入 Normal：`i` 输入、`esc` 回到 Normal，支持 `hjkl`、`dw`、`dd`、`yy/p`、`v/V`、`/` 搜索和 `u` / `ctrl+r` 撤销重做。`:w` 保存并继续编辑，`:wq` 保存退出（`ctrl+s` 不执行保存），`:q` 在未修改时退出，`:q!` 放弃修改。`ctrl+v` 仍用于文本、文件和图片粘贴；保存失败会保留编辑内容。切回普通编辑用 `herdr-outbox config editor builtin`。

服务单独管：

```bash
herdr-outbox server          # 启动后台服务（调度循环在这里）
herdr-outbox server stop     # 停止，等进程真正退出
herdr-outbox server status
```

### 用于 Rex

在 Rex 终端里运行 `herdr-outbox` 会自动选择 Rex。普通终端默认显示当前 block 的消息，新草稿也以当前 block 为目标。浮窗快捷键可用 `--origin-pane <block ID>` 指定打开浮窗的 pane，消息列表和新草稿的默认目标都会使用这个 pane。省略参数时，浮窗所在窗口只有一个其他 block 且它是同主机终端，才会自动选中它。按 `c` 可查看所有会话，按 `p` 可变更草稿目标。标签计数随面板筛选和搜索一起更新。在 Rex 外可用 `herdr-outbox --backend rex`，或用 `herdr-outbox --backend rex doctor` 检查连接。两种后端使用同一个发件箱界面、编辑器和发送流程。默认 Rex 数据目录是原默认目录加 `-rex`，可用 `--dir` 或 `HERDR_OUTBOX_DIR` 指定。用 `--backend herdr` 可显式选择 Herdr。

Rex 的目标树按主机 → 会话 → 窗口 → block 展开。`p` 选目标，`y` 可从树复制目标地址。CLI 的 `target <id> <地址>` 支持这个地址。在 Rex 外连接多个会话时，可用 `--session <ID 或唯一名称>` 指定默认焦点，选择器仍列出所有会话。

每个发件箱服务连接一个 Rex 主机。用 `--rex-server <主机名或地址>` 连接其他主机，或沿用 `REX_SERVER`。为各主机指定各自的 `--dir`，例如 `herdr-outbox --rex-server devbox --dir D:\outbox-devbox`。已保存的消息使用 Rex 主机 ID、会话 ID 和 block ID。异地主机上的终端通过它自己的 Rex 服务选择。

立即发送和定时发送通过 Rex 的终端输入接口提交文本。多行或含 Tab 的消息要求目标程序启用括号粘贴。完成队列要求目标程序通过 Rex 的 OSC 7501 协议上报主状态，并在轮询中观察到一次工作状态，随后等待它稳定进入空闲或完成状态。普通 shell 也可接收手动和定时消息。Rex 必须已运行。 [Rex CLI](https://www.superlogical.com/rex/docs/automate/cli) · [程序状态协议](https://www.superlogical.com/rex/docs/build/program-status)

## 命令

| 命令                                        | 说明                                                                   |
| ------------------------------------------- | ---------------------------------------------------------------------- |
| `new [文本…]`                               | 新建草稿                                                               |
| `ls [--json]`                               | 列出消息                                                               |
| `send <id\|all-ready>`                      | 立即发送                                                               |
| `arm <id> <触发>`                           | 设触发：`manual` / `completion` / `20m` / `09:30` / `2026-09-17 02:00` |
| `target <id> <面板>`                        | 指定目标（`wK:p1` 或面板标签）                                         |
| `log [n]` · `panes` · `doctor`              | 调度日志 / herdr 拓扑 / 连接体检                                       |
| `config editor builtin\|vim\|external`      | 切换编辑方式                                                           |
| `version` · `update` · `uninstall [--data]` | 版本 / 自更新 / 卸载                                                   |

全局选项：`--dir`（消息目录，或 `$HERDR_OUTBOX_DIR`）、`--session`、`--bin`、`--dry-run`（模拟后端，不真发）、`--interval`。

## 触发方式

- **手动**：按 `s` 或 `send` 时发
- **完成后**：记录目标代理的状态基线，等它从 working 稳定转为空闲后发一次；带防抖，状态抖动不会重复发
- **定时**：相对时间（`20m`、`1h30m`、`in 2 hours`）、当天时刻（`09:30`，已过则顺延明天）或完整日期（`09-17 02:00`、`2026-09-17 02:00`）

herdr 暂时连不上时，触发设置照样保存，后端恢复后自动补基线，不会丢。

## 存储

消息目录下每条消息一个 `.md` 文件：`---` 包起来的 YAML frontmatter 存元数据，之后是正文（即发给代理的内容）。编辑器只改正文；手改 frontmatter 也有效，程序每次都从磁盘重读。其余文件：`dispatch-log.jsonl`（调度记录）、`config.yaml`、`server.log`。

## 开发

```bash
make build     # 构建到当前目录（版本号由 git describe 注入）
make test      # go test ./...
make dist      # 交叉编译到 dist/
```

Windows 上改完代码：`make build` 后先 `.\herdr-outbox.exe server stop` 再重启服务，TUI 也要退出重开——旧进程不会自动换代码。

## 依赖

- Go 1.26.6+（GoEditor 依赖；允许自动工具链下载时由 Go 自动获取）
- [herdr](https://herdr.dev) - 终端工作区与 Agent 管理

## License

MIT
