// Package skills 是技能域：目录表读写、扫盘、安装/预览、三个技能工具、
// run 级盒子与折叠留痕（doc/52）。
//
// 内核（internal/runengine）不 import 本包：接本包只靠 runengine/skills_ports.go
// 里的注入点，由 internal/app 在 init / WireSkills 里装配。本包只用内核的导出符号，
// 不持有 *runengine.Store / *Server / *Worker。
package skills
