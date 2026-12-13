# internal/skills — 技能域（doc/52）

技能目录表读写、扫盘重扫、安装/预览/删除、三个技能工具、run 级盒子与作用域。
内核（`internal/runengine`）不 import 本包：接本包只靠 `runengine/skills_ports.go` 里的注入点，
由 `internal/app` 在 `init` / `WireSkills` 里装配。本包只用内核的导出符号，不持有
`*runengine.Store` / `*Server` / `*Worker`。

## 入口点

| 入口 | 谁调 | 说明 |
|---|---|---|
| `API.RegisterSkills` | `RouterFor` 经 `SkillRoutes` | `/api/skills*` 九条 |
| `NewSkillTools` | worker（注入点） | read/use/file + skill_install |
| `NewSkillBox` / `WithSkillBox` / `SkillReadRoots` | worker / agents / 沙箱围栏 | run 级技能根盒子 |
| `WithSkillScope` / `NormalizeSkillPolicy` | worker / product_store | 作用域 ctx |
| `RestoreSkillRoots` | worker 装配期 | 看板技能根补回 |
| `DiscardInstallProposal` / 安装文案 | questions / waittools | 对话内安装收尾 |
| `Store` 目录读写 | 内核薄封装 `SkillsCatalog` | List/Get/Disable/Loads/Lock |

## 有意未搬

- `skillops.go` / `skillslim.go` 留内核：与 compact / midfold / `*foldBox` 紧耦合（同沙箱域留下 `bash.go`）。
- 行模型 `SkillRow` / `SkillDisable` 与部分唯一索引留内核（`pgstore` 建表清单）。

## 这包不提供什么

- 不建表（迁移在内核）；不造折叠 skillOps / slim marker（仍在内核）。
- 不 import 沙箱域：PATH / 工具根经内核薄封装。
