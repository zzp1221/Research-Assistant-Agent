package scheduler

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"research-assistant-backend/internal/models"

	"github.com/google/uuid"
)

// ToolGateFunc returns the approval requirement for a tool_call node. The API
// layer injects it because the tool registry lives outside the scheduler.
type ToolGateFunc func(plan *models.PlanGraph, task *models.TaskNode) (models.RuntimeActionKind, string, map[string]any, string, bool)

// SetToolGate wires the tool approval policy. A nil gate keeps legacy plans
// running exactly as before.
func (s *Scheduler) SetToolGate(gate ToolGateFunc) {
	if s == nil {
		return
	}
	s.toolGate = gate
}

// runtimeActionForTask returns the important operation that should be gated
// before the task runs. Only real runtime-affecting tasks are gated.
func runtimeActionForTask(plan *models.PlanGraph, task *models.TaskNode) (models.RuntimeActionKind, string, map[string]any, string, bool) {
	if plan == nil || task == nil {
		return "", "", nil, "", false
	}
	spec := runtimeSpecForPlan(plan)
	switch task.Type {
	case "image_prepare":
		image := strings.TrimSpace(spec.BaseImage)
		if image == "" {
			image = "python:3.11-bullseye"
		}
		return models.RuntimeActionImagePull, runtimeActionTitle(plan, "拉取运行时镜像", "拉取论文运行时镜像"), map[string]any{
			"image":                 image,
			"registry":              imageRegistry(image),
			"expected_image_digest": spec.ImageDigest,
		}, "medium", true
	case "install_dependencies":
		deps := dependencySpecForPlan(plan, spec)
		if len(deps) == 0 {
			return "", "", nil, "", false
		}
		return models.RuntimeActionDependencyInstall, runtimeActionTitle(plan, "安装运行依赖", "安装论文依赖"), map[string]any{
			"packages": deps,
		}, "medium", true
	case "runtime_probe":
		if spec.GPURequired {
			return models.RuntimeActionGPUUse, "使用 GPU 运行论文实验", map[string]any{
				"gpu_type": spec.GPUType,
				"cuda":     spec.CUDAVersion,
			}, "high", true
		}
		if len(spec.DatasetRefs) > 0 {
			return models.RuntimeActionDatasetDownload, "下载论文数据集", map[string]any{
				"datasets": spec.DatasetRefs,
			}, "medium", true
		}
		if len(spec.ModelRefs) > 0 {
			return models.RuntimeActionModelDownload, "下载论文模型权重", map[string]any{
				"models": spec.ModelRefs,
			}, "high", true
		}
	}
	if requestsRuntimeNetwork(task, spec) {
		details := map[string]any{"network_access": true, "task_type": task.Type}
		return models.RuntimeActionNetworkAccess, "允许此任务访问网络", details, "medium", true
	}
	return "", "", nil, "", false
}

// Data preparation, benchmark execution and candidate validation use materialized
// inputs and stay offline, even when another task in the plan needs network access.
func requestsRuntimeNetwork(task *models.TaskNode, spec models.ReproductionRuntimeSpec) bool {
	if task == nil {
		return false
	}
	switch task.Type {
	case "paper_code_execute", "fix_and_rerun":
		return spec.NetworkAccess
	case "execute_code":
		requested, _ := task.Inputs["network_access"].(bool)
		return requested
	default:
		return false
	}
}

// runtimeActionTitle keeps the approval copy honest: a plotting plan is not a
// paper reproduction, so its dependency card must not claim to install paper
// dependencies.
func runtimeActionTitle(plan *models.PlanGraph, generic, paper string) string {
	if plan == nil {
		return generic
	}
	intentType := strings.ToLower(strings.TrimSpace(plan.IntentType))
	if strings.Contains(intentType, "paper") || strings.Contains(intentType, "reproduction") {
		return paper
	}
	return generic
}

func runtimeSpecForPlan(plan *models.PlanGraph) models.ReproductionRuntimeSpec {
	var spec models.ReproductionRuntimeSpec
	if plan == nil {
		return spec
	}
	artifact, ok := plan.Artifacts["reproduction_runtime_spec"]
	if !ok {
		return spec
	}
	_ = json.Unmarshal([]byte(artifact.EffectiveValue()), &spec)
	return spec
}

func dependencySpecForPlan(plan *models.PlanGraph, spec models.ReproductionRuntimeSpec) []string {
	if plan != nil {
		if artifact, ok := plan.Artifacts["dependency_spec"]; ok {
			var deps []string
			if json.Unmarshal([]byte(artifact.EffectiveValue()), &deps) == nil && len(deps) > 0 {
				return deps
			}
		}
	}
	deps := make([]string, 0, len(spec.PythonDependencies))
	for _, dep := range spec.PythonDependencies {
		if strings.TrimSpace(dep.Version) != "" {
			deps = append(deps, dep.Name+"=="+dep.Version)
		} else if strings.TrimSpace(dep.Name) != "" {
			deps = append(deps, dep.Name)
		}
	}
	return deps
}

func imageRegistry(image string) string {
	image = strings.TrimSpace(image)
	if image == "" {
		return ""
	}
	if !strings.Contains(image, "/") {
		return "docker.io"
	}
	first := strings.Split(image, "/")[0]
	if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
		return first
	}
	return "docker.io"
}

// prepareRuntimeGate is called by the scheduler before a task starts. It
// persists either a pending approval request or an auto-approved audit action.
func (s *Scheduler) prepareRuntimeGate(planID, taskID string) (*models.RuntimeActionRequest, bool, error) {
	var action *models.RuntimeActionRequest
	pending := false
	err := s.store.UpdatePlan(planID, func(plan *models.PlanGraph) error {
		task := getNodeByID(plan, taskID)
		if task == nil {
			return fmt.Errorf("task not found: %s", taskID)
		}
		kind, title, details, risk, needed := runtimeActionForTask(plan, task)
		if !needed && s.toolGate != nil {
			kind, title, details, risk, needed = s.toolGate(plan, task)
		}
		if !needed {
			return nil
		}
		if existing := findRuntimeAction(plan, taskID, kind); existing != nil {
			switch existing.Status {
			case models.RuntimeActionPending:
				task.Status = models.StatusAwaitingApproval
				plan.Status = models.StatusAwaitingApproval
				action = existing
				pending = true
				return nil
			case models.RuntimeActionApproved:
				action = existing
				return nil
			case models.RuntimeActionRejected:
				task.Status = models.StatusBlocked
				task.Error = "runtime action rejected by user: " + string(kind)
				plan.Status = models.StatusFailed
				plan.Outcome = models.OutcomeBlocked
				plan.MissingRequirements = append(plan.MissingRequirements, models.MissingRequirement{
					Kind: "user_rejected", Name: string(kind), Detail: task.Error, Remediation: "重新运行并允许该操作。",
				})
				action = existing
				return nil
			}
		}
		now := time.Now()
		action = &models.RuntimeActionRequest{
			ID:          "ra-" + uuid.NewString(),
			PlanID:      plan.ID,
			TaskID:      taskID,
			NodeType:    task.Type,
			Kind:        kind,
			Title:       title,
			Details:     details,
			Risk:        risk,
			Status:      models.RuntimeActionPending,
			RequestedAt: now,
		}
		plan.RuntimeActions = append(plan.RuntimeActions, *action)
		task.RuntimeActionIDs = append(task.RuntimeActionIDs, action.ID)
		if plan.RuntimePolicy.Mode == models.RuntimePermissionFullAccess {
			action.Status = models.RuntimeActionApproved
			action.AutoApproved = true
			action.DecidedAt = &now
			action.DecidedBy = "policy:full_access"
			plan.RuntimeActions[len(plan.RuntimeActions)-1] = *action
			return nil
		}
		task.Status = models.StatusAwaitingApproval
		plan.Status = models.StatusAwaitingApproval
		pending = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if action != nil {
		if action.Status == models.RuntimeActionApproved && !action.AutoApproved {
			return action, pending, nil
		}
		eventType := "runtime_action_requested"
		if action.Status == models.RuntimeActionApproved {
			eventType = "runtime_action_resolved"
		}
		if err := s.publishAndStore(planID, models.PlanEvent{
			PlanID:     planID,
			TaskID:     taskID,
			EventType:  eventType,
			TaskStatus: string(models.StatusAwaitingApproval),
			Payload: map[string]any{
				"action":        action,
				"auto_approved": action.AutoApproved,
			},
			Timestamp: time.Now(),
		}); err != nil {
			return nil, false, err
		}
	}
	return action, pending, nil
}

func findRuntimeAction(plan *models.PlanGraph, taskID string, kind models.RuntimeActionKind) *models.RuntimeActionRequest {
	if plan == nil {
		return nil
	}
	for i := len(plan.RuntimeActions) - 1; i >= 0; i-- {
		action := &plan.RuntimeActions[i]
		if action.TaskID != taskID || action.Kind != kind {
			continue
		}
		// Preserve historical actions in the audit trail. Only use decisions
		// made for this task, including its own full_access decision.
		if kind == models.RuntimeActionNetworkAccess && action.DecidedBy == "prior_approval" {
			continue
		}
		return action
	}
	return nil
}

// Cancel the legacy blanket network requests before they can expire and block
// plans restored after an upgrade. Keep the decisions in the audit history.
func cancelObsoleteNetworkApprovals(plan *models.PlanGraph, now time.Time) []models.PlanEvent {
	var events []models.PlanEvent
	spec := runtimeSpecForPlan(plan)
	for i := range plan.RuntimeActions {
		action := &plan.RuntimeActions[i]
		if action.Kind != models.RuntimeActionNetworkAccess || action.Status != models.RuntimeActionPending || action.Details["network_access"] != true {
			continue
		}
		task := getNodeByID(plan, action.TaskID)
		if task == nil || requestsRuntimeNetwork(task, spec) {
			continue
		}
		action.Status = models.RuntimeActionCanceled
		action.DecidedAt = &now
		action.DecidedBy = "system:offline_task"
		action.DecisionNote = "task does not require network access"
		if task.Status == models.StatusAwaitingApproval && pendingRuntimeActionFor(plan, task.ID) == nil {
			task.Status = models.StatusPending
			task.UpdatedAt = now
		}
		events = append(events, models.PlanEvent{
			PlanID: plan.ID, TaskID: task.ID, EventType: "runtime_action_resolved",
			TaskStatus: string(task.Status),
			Payload:    map[string]any{"action": action, "reason": "offline_task"}, Timestamp: now,
		})
	}
	if len(events) > 0 {
		if plan.Status == models.StatusAwaitingApproval && !hasAwaitingApproval(plan) && !hasPendingRuntimeAction(plan) {
			plan.Status = models.StatusPending
			if countInProgress(plan) > 0 {
				plan.Status = models.StatusInProgress
			}
		}
		plan.UpdatedAt = now
		updateApprovalWaitWindow(plan, now)
		fillMeta(plan)
	}
	return events
}

func hasAwaitingApproval(plan *models.PlanGraph) bool {
	if plan == nil {
		return false
	}
	for _, node := range plan.Nodes {
		if node != nil && node.Status == models.StatusAwaitingApproval {
			return true
		}
	}
	return false
}
