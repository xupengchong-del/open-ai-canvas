# 即梦百万系列视频插件（HappyWan）

该目录是 suanliai 中转站（`https://suanliai.top/v1`）「即梦百万系列/HappyWan(50-10-10/2-45秒/480P/720P/1080P)」视频协议的声明式插件源码。

后端从生成的 `happywan-videos.yingce-plugin` 包加载，不依赖系统内置 `host:` 适配器。

| 项目 | 值 |
| --- | --- |
| 插件 ID | `happywan-videos` |
| Provider ID | `happywan-videos` |
| 上游模型 ID | `即梦百万系列/HappyWan(50-10-10/2-45秒/480P/720P/1080P)` |
| 默认 Base URL | `https://suanliai.top/v1` |
| 创建接口 | `POST /v1/videos` |
| 查询接口 | `GET /v1/videos/{{taskId}}`（每 5 秒一次） |
| 结果下载 | 完成响应中的签名直链，或 `GET /v1/videos/{{taskId}}/content` |
| 鉴权 | 渠道配置 `apiKey`，请求头 `Authorization: Bearer <apiKey>` |

生成时长为整数 2–45 秒（缺省 5 秒），分辨率 480p / 720p / 1080p（忽略大小写，缺省 480p），画幅比例缺省 `16:9`。参考素材要求公网可直链 URL，最多 50 张图、10 条音频、10 条视频；不传素材时对应字段完全省略。

API Key 只由运行时渠道配置提供，不写入本插件任何源码、文档或构建产物。查询与下载必须使用创建任务时的同一个 API Key（任务按令牌隔离）。

字段、校验、请求模板与响应映射详见 [docs/interface.md](docs/interface.md)。

## 构建

```sh
sh plugin-packages/build-packages.sh --protocol happywan-videos
```

该命令先由 `embed-documentation.mjs` 把 README.md 与 docs/interface.md 回填到 `manifest.json` 的 `documentation` 字段，再打包为 `plugin-packages/happywan-videos.yingce-plugin`。

## 已知边界

- 参考素材字段名采用扁平 `images` / `videos` / `audios`（依据 sunli.txt 文案、同协议族插件与 `images` 字段被上游接受的实测结果确定，非 lxmone 底座的 `reference_*` 假定值）；文生视频（不传素材）不受字段名影响。
- 插件只声明视频能力，不做真实网络调用验证；正确性依赖上游契约与宿主声明式协议执行。
