# brief · tako 进度叙事

> 性质：**面试与对外叙事**，不是施工真源。  
> 能力状态与方案以 [`doc/16`](../doc/16-能力复刻总规划.md) 与 [`doc/`](../doc/README.md) 为准；本目录与真源冲突时改本目录。  
> 基线日期：2026-12-01。

## 怎么看

| 文件 | 用途 |
|---|---|
| [01-done.md](01-done.md) | 已经做成了什么 |
| [02-how.md](02-how.md) | 做成的部分是怎么做的（编排／Task／Flow 主线） |
| [04-runtime.md](04-runtime.md) | 压缩、沙箱、权限、文件竞争（横切详述） |
| [03-gap.md](03-gap.md) | 还缺什么、刻意后置什么、下一步 |
| [index.html](index.html) | 单页 H5，渲染上面 Markdown |

本地打开 H5（`file://` 常读不到同目录 md，请起静态服务）：

```bash
cd brief
python3 -m http.server 8765
# 浏览器打开 http://127.0.0.1:8765/
```

机制结构图仍在 [`doc/assets/`](../doc/assets/)（总览／run／编排／数据／Flow），与本目录分工不同：那边讲「怎么连」，这边讲「做到哪了」。

## 维护

改叙事先改对应 `.md`，再刷新 H5。不要在 HTML 里另写一份正文。
