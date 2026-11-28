package runengine

// 会话与项目图标（doc/50 侧栏右键菜单「更换图标」）：固定 emoji 白名单。
//
// 为什么是白名单不是自由输入：icon 会进列表响应落到每一个浏览器，服务端不约束的话，
// 内容与长度都由请求方说了算。固定集合让「非法值」只有一种来源——前后端集合不同步，
// 活体验收一次就能抓出来。前端选择器镜像同一份集合（web/src/TreeContextMenu.vue），
// 两边都以这里为准；改集合 = 改契约字节，快闸与验收用例同批动。
//
// 空串是合法值，语义 = 清除图标（复位成「没有标记」的默认态）。
// sessionIcons 是可选图标的全集；顺序即前端选择器的展示顺序。
var sessionIcons = []string{
	"📌", "🎯", "📚", "🧪", "🛠️", "💡", "🚀", "🌱",
	"🔥", "⭐", "🧩", "📝", "🗂️", "🐛", "✅", "🎨",
	"🔍", "🤖", "💬", "📈", "🧠", "⚡", "🌊", "🏠",
}

// ValidIcon 判断一个 icon 值是否合法：空串（清除）或集合内的一个 emoji。
func ValidIcon(icon string) bool {
	if icon == "" {
		return true
	}
	for _, v := range sessionIcons {
		if v == icon {
			return true
		}
	}
	return false
}

// iconData 是两个 icon 端点的请求体与成功响应体，同形：
//
//	请求  PATCH /api/sessions/:id/icon      {"icon":"🎯"}
//	响应  200 {"code":0,"message":"","data":{"icon":"🎯"}}
type iconData struct {
	Icon string `json:"icon"`
}
