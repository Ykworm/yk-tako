// writepath_err.go 是写路径（安装 / 上传 / 删除）的结构化失败与信封出口。
//
// 原先住在 skillinstall.go：工具根上传（toolroots）也在用同一套形状，
// 放在技能文件里造出「沙箱/工具根 → 技能」的假环。挪到内核底座后两边共用。
package runengine

import (
	"errors"

	"github.com/gin-gonic/gin"
)

// skillWriteErr 是写路径的结构化失败：HTTP 状态 + 业务码 + 弹窗文案。
//
// 为什么不用 fmt.Errorf 拼字符串再在上层猜码：安装有十来种失败，前端要靠码分支
// （「同名冲突，要不要覆盖？」与「包坏了」是两种交互），猜不出来。
type skillWriteErr struct {
	status int
	code   int
	msg    string
	// data 是可选的失败附带内容。116108（多候选未选择）要带候选清单：
	// 光一个码前端只能提示「请选一个」，选谁得靠 data.skills（§6.5）。
	data any
}

func (e *skillWriteErr) Error() string { return e.msg }

// Code 是业务码（域测试与跨包断言用）。
func (e *skillWriteErr) Code() int {
	if e == nil {
		return 0
	}
	return e.code
}

// skillWriteError 造一个写路径失败。
func skillWriteError(status, code int, msg string) *skillWriteErr {
	return &skillWriteErr{status: status, code: code, msg: msg}
}

// skillWriteErrorData 是带 data 的失败（目前只用于 116108 的候选清单）。
func skillWriteErrorData(status, code int, msg string, data any) *skillWriteErr {
	return &skillWriteErr{status: status, code: code, msg: msg, data: data}
}

// writeSkillWriteError 把写路径失败翻成信封。非 skillWriteErr（I/O、rename 失败）走 500：
// 那是盘/库的故障，不是用户输入的问题，给业务码只会让前端以为可以改输入重试。
func writeSkillWriteError(c *gin.Context, err error) {
	var werr *skillWriteErr
	if errors.As(err, &werr) {
		WriteEnvelope(c, werr.status, werr.code, werr.msg, werr.data)
		return
	}
	InternalError(c, err)
}
