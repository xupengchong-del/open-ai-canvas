# 即梦百万系列视频（HappyWan）接口字段

## 协议身份

- 插件 ID：`happywan-videos`；Provider ID：`happywan-videos`。
- 能力：`video`。
- 上游模型 ID：`即梦百万系列/HappyWan(50-10-10/2-45秒/480P/720P/1080P)`，由渠道模型配置的 `model` 透传，插件不改写成别名。
- 默认 Base URL：`https://suanliai.top/v1`。
- 鉴权驱动：`bearer`，渠道配置字段 `apiKey` 编译为 `Authorization: Bearer <apiKey>`。
- 参考媒体要求公网可直链的 HTTPS URL（`requiresPublicMediaUrls`）。
- 任务按令牌隔离：查询与下载必须使用创建时的同一个 API Key，否则上游返回 404。

## 配置字段

| 字段 | 类型 | 必填 | 含义 |
| --- | --- | --- | --- |
| `apiKey` | secret | 是 | suanliai 中转站 API Key，只经请求头发送，不写入 URL、日志或持久化正文。 |

## 统一字段映射

宿主向插件提交统一的视频生成请求，插件映射到上游字段：

| 统一字段 | 类型 | 必填 | 上游映射 | 说明 |
| --- | --- | --- | --- | --- |
| `model` | string | 是 | `model` | 上游模型 ID，固定为 HappyWan 模型卡片标注的完整字符串。 |
| `prompt` | string | 是 | `prompt` | 视频提示词。 |
| `duration` | integer | 否 | `seconds` | 生成时长（整数秒），2–45；缺省 5。 |
| `aspectRatio` | string | 否 | `aspect_ratio` | 画幅比例，缺省 `16:9`。 |
| `resolution` | string | 否 | `resolution` | `480p` / `720p` / `1080p`，`$lower` 归一为小写；缺省 `480p`。 |
| `images` | media[] | 否 | `images` | 参考图，最多 50 张，取 `media.value` 公开 URL。 |
| `videos` | media[] | 否 | `videos` | 参考视频，最多 10 条，取 `media.value` 公开 URL。 |
| `audios` | media[] | 否 | `audios` | 参考音频，最多 10 条，取 `media.value` 公开 URL。 |

## 时长与分辨率约束

- `seconds` 直接取整数 `duration`，**不做 `$toString`**。`duration > 0` 时原样透传，否则回落到缺省值 `5`（整数），保证上游收到的始终是整数。
- 校验规则：未指定时长（`duration <= 0`）视为合法并使用缺省值；一旦指定，必须满足 `2 <= duration <= 45`。因此不存在小于 2 的秒数被提交到上游的路径。
- 下限为何设为 2：上游虽接受 `seconds=1`（实测返回 `queued` 与 `task_id`），但按 2 秒计费，故本插件下限设为 2 秒，避免以 1 秒预期产生 2 秒费用。
- `resolution` 先 `$coalesce` 到 `480p`，再 `$trim` + `$lower`，只接受 `480p`、`720p`、`1080p`；`720P` 等大小写变体会归一为 `720p`。
- 参考素材数量上限由 provider 的 `validations` 约束：图 ≤ 50、音频 ≤ 10、视频 ≤ 10。

## 创建请求

`POST /v1/videos`，`Content-Type: application/json`，请求头带 `Idempotency-Key: request.extra.idempotencyKey`（由宿主为每个业务任务注入，网络重试保留同 Key 同 body）。

请求体仅包含下列字段，不传素材时三个参考字段用 `$omitEmpty` 完全省略：

```json
{
  "model": "即梦百万系列/HappyWan(50-10-10/2-45秒/480P/720P/1080P)",
  "prompt": "<视频提示词>",
  "seconds": 5,
  "aspect_ratio": "16:9",
  "resolution": "480p",
  "images": ["https://..."],
  "videos": ["https://..."],
  "audios": ["https://..."]
}
```

受理响应（HTTP 200 仅表示受理，不代表出片或已扣费）：

```json
{
  "created_at": 1795151396,
  "id": "task_xxxxxxxxxxxxxxxxxxxxxxxx",
  "object": "video",
  "progress": 0,
  "status": "queued",
  "task_id": "task_xxxxxxxxxxxxxxxxxxxxxxxx"
}
```

## 查询与状态

`GET /v1/videos/{{taskId}}`，`intervalSeconds: 5`。状态归一：

- `queued` / `in_progress` 继续执行中处理；
- `failed` 读取 `error.message`（本次不扣费），同时扫描 `errorPaths: ["error.message", "error.code"]` 与 `messagePaths`；
- `completed` 进入下载。

`taskId` 依次从 `id`、`task_id`、`taskId` 取值；`status` 依次从 `status`、`state` 取值。

## 结果与下载

完成响应示例：

```json
{
  "status": "completed",
  "progress": 100,
  "url": "https://suanliai.top/v1/videos/task_xxx/content?expires=...&video_signature=...",
  "video_url": "<同上>",
  "result_url": "<同上>",
  "download_url": "<同上>",
  "task_id": "task_xxxxxxxxxxxxxxxxxxxxxxxx"
}
```

- `response.videos` 按下述顺序归一取第一个非空值：`url`、`video_url`、`result_url`、`download_url`、`metadata.direct_url`、`data.url`、`data.video_url`、`data.download_url`。四个 happywan 字段全部覆盖。
- 下载链接已带签名，直接 `curl -L` 下载即可；签名链接是临时地址，故 `resultEphemeral: true`。
- 备用下载操作：`GET /v1/videos/{{taskId}}/content`，请求头 `Accept: video/mp4`，同样带渠道 API Key。下载失败只重试下载，不重新提交生成任务。

## 兼容边界

- 参考素材字段名使用扁平 `images` / `videos` / `audios`：依据 sunli.txt 对 audios 裁剪与 videos 超限的文案、同协议族 `seedance-videos-compatible` 与 `video-order-v1` 的字段名，以及 `images` 字段被上游接受（`queued`）的实测结果确定；上游是 suanliai.top（NewAPI/Seedance 兼容网关），不是 lxmone.xyz。**文生视频（不传素材）不受字段名影响**。
- 少数渠道可能不支持 `seconds` / `aspect_ratio` / `resolution` 统一兼容字段；本插件不自动删字段，遇到上游明确提示不支持时需在渠道侧调整。
- 满参（50 图 / 10 音 / 10 视频）不保证成功，建议先用最小参数（仅 `model` + `prompt`）跑通后逐个增加素材。

## 构建

`sh plugin-packages/build-packages.sh --protocol happywan-videos`。构建脚本会把本文件与 README.md 回填到 `manifest.json` 的 `documentation` 字段，并生成 `plugin-packages/happywan-videos.yingce-plugin`。

<!-- YINGCE_MANIFEST_CONTRACT_START -->
## Manifest 完整接口定义

以下 JSON 与插件包内实际 `manifest.json` 逐字段一致，覆盖插件身份、权限、配置、鉴权、参数、校验、创建、Agent、查询、取消、结果下载、响应和 Agent 响应映射。`documentation` 字段的值就是当前完整文档；为避免文档在自身内部无限递归，JSON 中仅用等义占位文本表示正文。

```json
{
  "apiVersion": "yingce.plugin/v2",
  "id": "happywan-videos",
  "name": "即梦百万系列视频（HappyWan）",
  "version": "1.0.0",
  "author": "Yingce",
  "description": "即梦百万系列 / HappyWan（50-10-10）视频协议：suanliai.top /v1/videos，整数 seconds 2-45、resolution 480p/720p/1080p，支持公网直链参考图/音/视频。",
  "documentation": "<当前插件的完整 documentation，由 README.md 与 docs/interface.md 拼接而成；为避免 JSON 递归，此处不重复展开正文。>",
  "permissions": [
    "generation.run",
    "media.read"
  ],
  "configuration": {
    "fields": [
      {
        "name": "apiKey",
        "type": "secret",
        "label": "API Key",
        "required": true
      }
    ]
  },
  "contributes": {
    "providers": [
      {
        "id": "happywan-videos",
        "videoReferences": {
          "layout": "reference-images",
          "token": "参考图{n}"
        },
        "label": "即梦百万系列 / HappyWan 视频",
        "description": "即梦百万系列/HappyWan(50-10-10/2-45秒/480P/720P/1080P)：POST /v1/videos，整数 seconds(2-45)、resolution(480p/720p/1080p)、aspect_ratio，扁平 images/videos/audios 公网 URL 数组。",
        "capabilities": [
          "video"
        ],
        "scopes": [
          "admin.system-channel",
          "user.custom-channel",
          "canvas",
          "creation",
          "agent"
        ],
        "baseUrl": "https://suanliai.top/v1",
        "requiresPublicMediaUrls": true,
        "auth": {
          "type": "bearer",
          "field": "apiKey"
        },
        "parameters": [
          {
            "name": "model",
            "type": "string",
            "required": true,
            "mapping": "model",
            "description": "上游模型 ID，请填 即梦百万系列/HappyWan(50-10-10/2-45秒/480P/720P/1080P)。"
          },
          {
            "name": "prompt",
            "type": "string",
            "required": true,
            "mapping": "prompt",
            "description": "视频提示词。"
          },
          {
            "name": "images",
            "type": "media[]",
            "required": false,
            "mapping": "images",
            "description": "参考图片，最多 50 张，须为公网可直链 URL。"
          },
          {
            "name": "videos",
            "type": "media[]",
            "required": false,
            "mapping": "videos",
            "description": "参考视频，最多 10 条，须为公网可直链 URL。"
          },
          {
            "name": "audios",
            "type": "media[]",
            "required": false,
            "mapping": "audios",
            "description": "参考音频，最多 10 条，须为公网可直链 URL。"
          },
          {
            "name": "duration",
            "type": "integer",
            "required": false,
            "mapping": "seconds",
            "description": "生成时长（整数秒），2-45 秒，缺省 5 秒。"
          },
          {
            "name": "aspectRatio",
            "type": "string",
            "required": false,
            "mapping": "aspect_ratio",
            "description": "画幅比例，缺省 16:9。"
          },
          {
            "name": "resolution",
            "type": "string",
            "required": false,
            "mapping": "resolution",
            "description": "分辨率 480p/720p/1080p，忽略大小写并输出小写，缺省 480p。"
          }
        ],
        "validations": [
          {
            "assert": {
              "$gt": [
                {
                  "$len": {
                    "$trim": {
                      "$ref": "request.model"
                    }
                  }
                },
                0
              ]
            },
            "message": "请填写上游模型 ID"
          },
          {
            "assert": {
              "$gt": [
                {
                  "$len": {
                    "$trim": {
                      "$ref": "request.prompt"
                    }
                  }
                },
                0
              ]
            },
            "message": "请填写视频提示词"
          },
          {
            "assert": {
              "$or": [
                {
                  "$lte": [
                    {
                      "$ref": "request.duration"
                    },
                    0
                  ]
                },
                {
                  "$and": [
                    {
                      "$gte": [
                        {
                          "$ref": "request.duration"
                        },
                        2
                      ]
                    },
                    {
                      "$lte": [
                        {
                          "$ref": "request.duration"
                        },
                        45
                      ]
                    }
                  ]
                }
              ]
            },
            "message": "HappyWan 生成时长须为 2-45 秒的整数"
          },
          {
            "assert": {
              "$in": [
                {
                  "$lower": {
                    "$trim": {
                      "$coalesce": [
                        {
                          "$ref": "request.resolution"
                        },
                        "480p"
                      ]
                    }
                  }
                },
                [
                  "480p",
                  "720p",
                  "1080p"
                ]
              ]
            },
            "message": "HappyWan 分辨率只支持 480p、720p、1080p"
          },
          {
            "assert": {
              "$lte": [
                {
                  "$len": {
                    "$coalesce": [
                      {
                        "$ref": "request.images"
                      },
                      []
                    ]
                  }
                },
                50
              ]
            },
            "message": "HappyWan 参考图最多 50 张"
          },
          {
            "assert": {
              "$lte": [
                {
                  "$len": {
                    "$coalesce": [
                      {
                        "$ref": "request.audios"
                      },
                      []
                    ]
                  }
                },
                10
              ]
            },
            "message": "HappyWan 参考音频最多 10 条"
          },
          {
            "assert": {
              "$lte": [
                {
                  "$len": {
                    "$coalesce": [
                      {
                        "$ref": "request.videos"
                      },
                      []
                    ]
                  }
                },
                10
              ]
            },
            "message": "HappyWan 参考视频最多 10 条"
          }
        ],
        "create": {
          "method": "POST",
          "path": "/v1/videos",
          "contentType": "application/json",
          "headers": {
            "Idempotency-Key": {
              "$ref": "request.extra.idempotencyKey"
            }
          },
          "body": {
            "model": {
              "$ref": "request.model"
            },
            "prompt": {
              "$ref": "request.prompt"
            },
            "seconds": {
              "$if": {
                "condition": {
                  "$gt": [
                    {
                      "$ref": "request.duration"
                    },
                    0
                  ]
                },
                "then": {
                  "$ref": "request.duration"
                },
                "else": 5
              }
            },
            "resolution": {
              "$lower": {
                "$coalesce": [
                  {
                    "$ref": "request.resolution"
                  },
                  "480p"
                ]
              }
            },
            "aspect_ratio": {
              "$coalesce": [
                {
                  "$ref": "request.aspectRatio"
                },
                "16:9"
              ]
            },
            "images": {
              "$omitEmpty": {
                "$map": {
                  "from": {
                    "$sortByOrder": {
                      "$ref": "request.images"
                    }
                  },
                  "as": "media",
                  "in": {
                    "$ref": "media.value"
                  }
                }
              }
            },
            "videos": {
              "$omitEmpty": {
                "$map": {
                  "from": {
                    "$ref": "request.videos"
                  },
                  "as": "media",
                  "in": {
                    "$ref": "media.value"
                  }
                }
              }
            },
            "audios": {
              "$omitEmpty": {
                "$map": {
                  "from": {
                    "$ref": "request.audios"
                  },
                  "as": "media",
                  "in": {
                    "$ref": "media.value"
                  }
                }
              }
            }
          }
        },
        "poll": {
          "method": "GET",
          "path": "/v1/videos/{{taskId}}",
          "intervalSeconds": 5
        },
        "result": {
          "method": "GET",
          "path": "/v1/videos/{{taskId}}/content",
          "headers": {
            "Accept": "video/mp4"
          }
        },
        "response": {
          "taskId": {
            "$coalesce": [
              {
                "$ref": "response.id"
              },
              {
                "$ref": "response.task_id"
              },
              {
                "$ref": "response.taskId"
              },
              "taskId"
            ]
          },
          "status": {
            "$coalesce": [
              {
                "$ref": "response.status"
              },
              {
                "$ref": "response.state"
              },
              "pending"
            ]
          },
          "message": {
            "$coalesce": [
              {
                "$ref": "response.error.message"
              },
              {
                "$ref": "response.message"
              },
              {
                "$ref": "response.fail_reason"
              }
            ]
          },
          "videos": {
            "$coalesce": [
              {
                "$ref": "response.url"
              },
              {
                "$ref": "response.video_url"
              },
              {
                "$ref": "response.result_url"
              },
              {
                "$ref": "response.download_url"
              },
              {
                "$ref": "response.metadata.direct_url"
              },
              {
                "$ref": "response.data.url"
              },
              {
                "$ref": "response.data.video_url"
              },
              {
                "$ref": "response.data.download_url"
              }
            ]
          },
          "errorPaths": [
            "error.message",
            "error.code"
          ],
          "messagePaths": [
            "error.message",
            "message"
          ],
          "resultEphemeral": true
        }
      }
    ]
  }
}
```
<!-- YINGCE_MANIFEST_CONTRACT_END -->
