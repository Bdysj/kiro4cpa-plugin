# Kiro 原生缓存断点 · 维护说明

这是 `Bdysj/kiro4cpa-plugin` 的 `fix/kiro-native-cache` 分支，不是上游正式版。基线为 `AkkunYo/kiro4cpa-plugin` 的 v1.0.14 (`26475834`)，保留 CPA SDK v8.0.35。`main` 用于跟踪上游。版本 `1.0.15-bdysj.2` 是候选版本，不能把断点发送成功当作命中证明。

### 独立积分上报（默认关闭）

在 `plugins.configs.kiro4cpa` 单独指定 `native_credits_model: claude-opus-5.5` 可将成功响应中唯一有效的 `meteringEvent` 积分作为 `usage_measurements` 交给支持该协议的宿主。仅适用于 `api_domain: kiro`，不要求同时启用断点转换。流式只附于最后的内部回调，不在用户消息、SSE 或缓存字段中插入积分。重复、缺失、格式异常或错误响应不产生积分计量；显式零不是缺失。清空此键即可关闭。

旧宿主 v8.1.11 不支持此计量协议；仅更新本插件不能完成积分结算。必须另行验证宿主对 `kiro4cpa:credits` 的传递、同笔预扣关联、精确计费、其他路由不变以及真实缓存验收，不能据模拟结果上线。

## 测试环境启用

只在现有 `plugins.configs.kiro4cpa` 中加入 `native_cache_model`，不要替换整个 `plugins` 配置：

```yaml
plugins:
  configs:
    kiro4cpa:
      enabled: true
      native_cache_model: claude-opus-5.5
```

- 仅 `api_domain: kiro` 下精确匹配一个规范化后的模型 ID。不使用通配符；未配置、空字符串、非目标模型和 `amazonaws` 域名均关闭断点转换。保留其他现有键。
- 参考 [kiroRelayRouter 的分段思路](https://github.com/Bdysj/kiroRelayRouter/blob/bb3a276ca454e8ed8e222d3ac00388b21c70ea3a/kiroProxy/src/main/java/cn/app/kiroproxy/protocol/AnthropicMessagesAdapter.java#L74-L105)，方向不同：这里把 Claude Messages 的显式 `cache_control.type: ephemeral` 转为原生 `cachePoint: {type: default}`。最多四处：最后一个有标记的声明工具之后、系统文本末尾、最近两个显式标记的用户轮次末尾。工具使用单独的 [Tool 联合类型成员](https://github.com/aws/amazon-q-developer-cli/blob/15cc8f3cd18c4272925ce1c7053268eedff1ea0a/crates/amzn-codewhisperer-streaming-client/src/protocol_serde/shape_tool.rs)，不是向 schema 塞字段。标记工具列表中空白描述使用已有工具名。
- 合并连续用户消息后只保留末尾可表达的断点；不跨过动态尾部、不标记孤立工具结果、不为去重后边界含糊的工具列表插入断点。不转换助手块、顶层自动缓存或无标记内容。`5m` / `1h` 仅接受为客户端提示，Kiro 决定实际期限。
- 不存储提示词或响应，不重放模型答案，不改变账号路由或凭证管理。保留原有 `metadata.user_id` 会话 UUID 逻辑。不要用共享 API Key 充当会话标识。
- 保留部署分支的图片输入估算和执行时上下文上限。估算只影响缺失用量时的本地计数，不代表账单。`metadataEvent` / `messageMetadataEvent` 的 `tokenUsage` 优先；完全没有计数时不添加缓存字段。兼容基线：部分计数字段缺失时其余项可能补零，不能据此判断原生是否命中。

## 构建和验收

```sh
go test -mod=readonly -race -cover -count=1 ./...
go vet -mod=readonly ./...
node --test scripts/connect_page.test.cjs
git diff --check
test -z "$(gofmt -l .)"
# 在 Linux amd64 + cgo 环境中运行，保留 go:embed 使用的 HTML 和 SVG：
mkdir -p bin/linux/amd64
CGO_ENABLED=1 go build -mod=readonly -trimpath -buildmode=c-shared -ldflags='-s -w' \
  -o bin/linux/amd64/kiro4cpa-v1.0.15-bdysj.2.so .
sha256sum bin/linux/amd64/*.so
```

1. 对比旧版和候选版：独立临时目录、测试配置、假密钥、无生产挂载。宿主应显示候选版本注册成功。对照非 Kiro 的模拟提供商，检查路由、请求次数、模型和缓存计数均不变。流式及非流式分别覆盖 0、缺失、部分、非零和多帧计数，以及图片、工具、其他模型和禁用开关。
2. 单独使用已授权测试账号和合成长前缀，保持账号、模型、区域、工具和会话不变。确认实际原生请求的断点形状；只记录脱敏数值，不记录凭证和正文。检查完整原生事件，以及流式最终 `message_delta.usage` 与非流式 `usage`。用模拟回包验证透传不等于真实命中。
3. **上线门槛**：第二次原生 `tokenUsage.cacheReadInputTokens > 0`，且下游 `cache_read_input_tokens` 一致，其他提供商回归通过。单看 credits 下降、请求耗时或共享前缀长度均不够。缺少真实计数时停止，不发布、不切生产。

## 升级与回滚

1. 给已验证的构建记录源码提交、工具链、产物校验值、旧版本和宿主版本。先备份旧动态库及原插件配置到插件扫描目录之外。备份与凭据不得入库。
2. 只替换对应架构的 Kiro 插件并选择候选版本。核对宿主实际加载的版本，不只检查文件名；先保持开关关闭，验证健康和其他路由，再仅启用目标模型。不要更改全局调度策略。
3. 异常时先清空 `native_cache_model` 并核对重载；如不恢复，切回备份的旧版本与原 Kiro 配置，重新验证版本、健康、Kiro 及非 Kiro 对照请求。若热重载不可用，先约定维护窗口，不直接重启共享服务。
4. 后续先 `git fetch upstream --tags`，比较 SDK、宿主 ABI、图片估算、事件和协议转换的变化。新分支逐项移植并重跑以上检查；不要直接覆盖生产，不要在调试时推送发布标签。
