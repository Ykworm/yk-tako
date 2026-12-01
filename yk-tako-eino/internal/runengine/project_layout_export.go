package runengine

// ProjectLayoutDirs 导出项目目录诊断信息（供 app → dialogue 注入）。
func ProjectLayoutDirs(root, tenantID, workspaceID string) (container, content, runtime string, ready bool, version int, needsMigration bool, err error) {
	container, err = projectContainerDir(root, tenantID, workspaceID)
	if err != nil {
		return
	}
	content, err = projectContentDir(root, tenantID, workspaceID)
	if err != nil {
		return
	}
	runtime, err = projectRuntimeDir(root, tenantID, workspaceID)
	if err != nil {
		return
	}
	ready, err = projectLayoutReady(root, tenantID, workspaceID)
	if err != nil {
		return
	}
	needsMigration, err = projectLayoutNeedsMigration(root, tenantID, workspaceID)
	if err != nil {
		return
	}
	version = 0
	if ready {
		var layout *projectLayout
		layout, err = readProjectLayout(container)
		if err != nil {
			return
		}
		if layout != nil {
			version = layout.FormatVersion
		}
	}
	return
}