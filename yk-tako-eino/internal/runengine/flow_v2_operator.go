package runengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func RunFlowV2HostClearanceCommand(ctx context.Context, pgDSN, roleAdminDSN, workspaceRoot, executionID, hostID, bootID string, pgid int, reason string, confirm bool) error {
	if !confirm {
		return errors.New("explicit -confirm is required")
	}
	if strings.TrimSpace(roleAdminDSN) == "" {
		return errors.New("TAKO_FLOW_ROLE_ADMIN_DSN is required for operator clearance")
	}
	if executionID == "" || strings.TrimSpace(hostID) == "" || strings.TrimSpace(bootID) == "" || pgid <= 1 || strings.TrimSpace(reason) == "" {
		return errors.New("execution id, host, boot, process group and nonempty reason are required")
	}
	if workspaceRoot == "" || !filepath.IsAbs(workspaceRoot) {
		return errors.New("workspace root must be absolute")
	}
	store, err := OpenFlowDriverStore(ctx, pgDSN, workspaceRoot)
	if err != nil {
		return err
	}
	defer CloseFlowDriverStore(store)
	execution, err := store.GetFlowRuntimeExecutionV2(ctx, executionID)
	if err != nil {
		return err
	}
	var instance FlowDriverInstance
	if err := store.db.WithContext(ctx).Where("instance_id=?", execution.DriverInstanceID).First(&instance).Error; err != nil {
		return fmt.Errorf("load Flow Driver instance for clearance: %w", err)
	}
	if err := validateFlowHostClearanceIdentity(execution, instance, hostID, bootID, pgid); err != nil {
		return err
	}
	localHost, err := os.Hostname()
	if err != nil || localHost == "" {
		return errors.New("resolve operator host identity failed")
	}
	operator := fmt.Sprintf("operator:%s:%d:%s", localHost, os.Getpid(), flowAcceptanceTime())
	if err := store.RecordFlowDriverDeathV2(ctx, executionID, operator); err != nil {
		return err
	}
	if err := store.AttestFlowExecutionClearanceV2(ctx, executionID, operator, reason); err != nil {
		return err
	}
	return nil
}

func validateFlowHostClearanceIdentity(execution FlowExecution, instance FlowDriverInstance, hostID, bootID string, pgid int) error {
	if execution.DriverInstanceID == "" || execution.DriverPID == nil || execution.DriverProcessStart == "" {
		return errors.New("execution has no persisted Driver identity to attest")
	}
	if instance.InstanceID != execution.DriverInstanceID || instance.HostID == "" || instance.BootID == "" ||
		instance.HostID != hostID || instance.BootID != bootID {
		return errors.New("operator host/boot identity does not match the persisted Driver instance")
	}
	if instance.PID != *execution.DriverPID || instance.ProcessStart != execution.DriverProcessStart {
		return errors.New("persisted Driver instance and execution identities disagree")
	}
	roster, err := flowRuntimeRoster(execution.RootPIDsJSON)
	if err != nil {
		return err
	}
	for _, process := range roster {
		if process.Role == "driver" && process.PID == int(instance.PID) && process.PGID == pgid && process.ProcessStart == instance.ProcessStart {
			return nil
		}
	}
	if pgid == int(instance.PID) && execution.RootCgroup != "" {
		return nil
	}
	return errors.New("operator process group does not match the persisted Driver identity")
}
