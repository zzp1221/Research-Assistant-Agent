package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"research-assistant-backend/internal/models"
	"research-assistant-backend/internal/store"
)

func runtimeGateTestPlan(mode models.RuntimePermissionMode) *models.PlanGraph {
	spec := models.ReproductionRuntimeSpec{
		Version:            "reproduction.runtime/v1",
		Language:           "python",
		BaseImage:          "python:3.11-bullseye",
		PythonDependencies: []models.PackageSpec{{Name: "mock", Version: "2.0.0"}},
	}
	specJSON, _ := json.Marshal(spec)
	depsJSON, _ := json.Marshal([]string{"mock==2.0.0"})
	return &models.PlanGraph{
		ID:     "plan-runtime-gate",
		Status: models.StatusInProgress,
		RuntimePolicy: models.RuntimePolicy{
			Mode: mode,
		},
		Artifacts: map[string]models.Artifact{
			"reproduction_runtime_spec": {Key: "reproduction_runtime_spec", Value: string(specJSON)},
			"dependency_spec":           {Key: "dependency_spec", Value: string(depsJSON)},
		},
		Nodes: []*models.TaskNode{{
			ID:                "task-install",
			Type:              "install_dependencies",
			AssignedTo:        "sandbox_agent",
			Status:            models.StatusReady,
			RequiredArtifacts: []string{"reproduction_runtime_spec", "dependency_spec"},
			OutputArtifacts:   []string{"prepared_runtime", "dependency_install_report"},
		}},
	}
}

func TestPrepareRuntimeGateConfirmCreatesPendingAction(t *testing.T) {
	st := store.NewMemoryPlanStore()
	plan := runtimeGateTestPlan(models.RuntimePermissionConfirmImportant)
	if err := st.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	s := NewScheduler(st, nil, nil, 1)
	action, pending, err := s.prepareRuntimeGate(plan.ID, "task-install")
	if err != nil {
		t.Fatal(err)
	}
	if action == nil || action.Status != models.RuntimeActionPending || !pending {
		t.Fatalf("unexpected action: %#v pending=%v", action, pending)
	}
	updated, _ := st.GetPlan(plan.ID)
	if updated.Status != models.StatusAwaitingApproval {
		t.Fatalf("plan status=%s, want awaiting_approval", updated.Status)
	}
	if updated.Nodes[0].Status != models.StatusAwaitingApproval {
		t.Fatalf("task status=%s, want awaiting_approval", updated.Nodes[0].Status)
	}
}

func TestPrepareRuntimeGateFullAccessAutoApproves(t *testing.T) {
	st := store.NewMemoryPlanStore()
	plan := runtimeGateTestPlan(models.RuntimePermissionFullAccess)
	if err := st.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	s := NewScheduler(st, nil, nil, 1)
	action, pending, err := s.prepareRuntimeGate(plan.ID, "task-install")
	if err != nil {
		t.Fatal(err)
	}
	if action == nil || action.Status != models.RuntimeActionApproved || !action.AutoApproved || pending {
		t.Fatalf("unexpected action: %#v pending=%v", action, pending)
	}
	updated, _ := st.GetPlan(plan.ID)
	if updated.Status != models.StatusInProgress {
		t.Fatalf("plan status=%s, want in_progress", updated.Status)
	}
	if updated.Nodes[0].Status != models.StatusReady {
		t.Fatalf("task status=%s, want ready", updated.Nodes[0].Status)
	}
}

func TestAllTerminalTreatsAwaitingApprovalAsNonTerminal(t *testing.T) {
	plan := &models.PlanGraph{Nodes: []*models.TaskNode{{ID: "t", Status: models.StatusAwaitingApproval}}}
	if allTerminal(plan) {
		t.Fatal("awaiting_approval must not be treated as terminal")
	}
}

func networkGateTestPlan() *models.PlanGraph {
	spec, _ := json.Marshal(models.ReproductionRuntimeSpec{
		Version:       "runtime.spec/v1",
		Language:      "python",
		BaseImage:     "python:3.11-bullseye",
		NetworkAccess: true,
	})
	return &models.PlanGraph{
		ID:         "plan-network-gate",
		IntentType: "Paper_Reproduction",
		Status:     models.StatusInProgress,
		RuntimePolicy: models.RuntimePolicy{
			Mode: models.RuntimePermissionConfirmImportant,
		},
		Artifacts: map[string]models.Artifact{
			"reproduction_runtime_spec": {Key: "reproduction_runtime_spec", Value: string(spec)},
		},
		Nodes: []*models.TaskNode{{
			ID:         "task-execute",
			Type:       "paper_code_execute",
			AssignedTo: "research_coding_agent",
			Status:     models.StatusReady,
		}},
	}
}

func TestNetworkAccessGateCreatedForExecutionTask(t *testing.T) {
	planStore := store.NewMemoryPlanStore()
	plan := networkGateTestPlan()
	if err := planStore.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	runner := NewScheduler(planStore, NewDefaultTaskExecutor(), &NoopEventPublisher{}, 1)
	action, pending, err := runner.prepareRuntimeGate(plan.ID, plan.Nodes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !pending || action == nil || action.Kind != models.RuntimeActionNetworkAccess {
		t.Fatalf("action=%#v pending=%v", action, pending)
	}
	if action.Title != "允许此任务访问网络" {
		t.Fatalf("title=%q", action.Title)
	}
	stored, _ := planStore.GetPlan(plan.ID)
	if stored.Status != models.StatusAwaitingApproval {
		t.Fatalf("plan status=%s", stored.Status)
	}
	if stored.Nodes[0].Status != models.StatusAwaitingApproval {
		t.Fatalf("task status=%s", stored.Nodes[0].Status)
	}
}

func TestRuntimeActionRejectionBlocksPlan(t *testing.T) {
	planStore := store.NewMemoryPlanStore()
	plan := networkGateTestPlan()
	if err := planStore.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	runner := NewScheduler(planStore, NewDefaultTaskExecutor(), &NoopEventPublisher{}, 1)
	action, _, err := runner.prepareRuntimeGate(plan.ID, plan.Nodes[0].ID)
	if err != nil || action == nil {
		t.Fatalf("prepare gate: %v", err)
	}
	if err := planStore.UpdatePlan(plan.ID, func(current *models.PlanGraph) error {
		for index := range current.RuntimeActions {
			if current.RuntimeActions[index].ID == action.ID {
				current.RuntimeActions[index].Status = models.RuntimeActionRejected
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, pending, err := runner.prepareRuntimeGate(plan.ID, plan.Nodes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if pending {
		t.Fatal("rejected action must not keep the plan pending")
	}
	stored, _ := planStore.GetPlan(plan.ID)
	if stored.Status != models.StatusFailed || stored.Outcome != models.OutcomeBlocked {
		t.Fatalf("plan status=%s outcome=%s", stored.Status, stored.Outcome)
	}
	if stored.Nodes[0].Status != models.StatusBlocked {
		t.Fatalf("task status=%s", stored.Nodes[0].Status)
	}
	found := false
	for _, missing := range stored.MissingRequirements {
		if missing.Kind == "user_rejected" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing user_rejected requirement: %#v", stored.MissingRequirements)
	}
}

func TestPriorNetworkApprovalDoesNotAuthorizeNewTask(t *testing.T) {
	planStore := store.NewMemoryPlanStore()
	plan := networkGateTestPlan()
	now := time.Now()
	plan.RuntimeActions = []models.RuntimeActionRequest{
		{ID: "ra-prior", TaskID: "another-task", Kind: models.RuntimeActionNetworkAccess,
			Status: models.RuntimeActionApproved, RequestedAt: now, DecidedAt: &now, DecidedBy: "tester"},
		{ID: "ra-inherited", TaskID: plan.Nodes[0].ID, Kind: models.RuntimeActionNetworkAccess,
			Status: models.RuntimeActionApproved, RequestedAt: now, DecidedAt: &now, DecidedBy: "prior_approval", AutoApproved: true},
	}
	if networkAccessApproved(plan, plan.Nodes[0]) {
		t.Fatal("legacy plan-wide permission granted access to a different task")
	}
	if err := planStore.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	runner := NewScheduler(planStore, NewDefaultTaskExecutor(), &NoopEventPublisher{}, 1)
	action, pending, err := runner.prepareRuntimeGate(plan.ID, plan.Nodes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !pending || action == nil || action.AutoApproved || action.Status != models.RuntimeActionPending {
		t.Fatalf("action=%#v pending=%v, want a task-specific request", action, pending)
	}
}

func TestOfflineResearchTasksRunWithoutNetworkApproval(t *testing.T) {
	for _, kind := range []string{
		"paper_code_execute", "fix_and_rerun", "execute_code",
		"benchmark_dataset_audit", "benchmark_split_materialize", "benchmark_adapter_preflight", "benchmark_execute",
		"autoresearch_run", "autoresearch_validate", "experiment_dataset_prepare", "experiment_run",
	} {
		t.Run(kind, func(t *testing.T) {
			plan := networkGateTestPlan()
			if kind == "paper_code_execute" || kind == "fix_and_rerun" {
				delete(plan.Artifacts, "reproduction_runtime_spec")
			}
			task := plan.Nodes[0]
			task.Type = kind
			plan.RuntimeActions = []models.RuntimeActionRequest{{
				ID: "ra-old", TaskID: task.ID, Kind: models.RuntimeActionNetworkAccess, Status: models.RuntimeActionApproved,
			}}
			planStore := store.NewMemoryPlanStore()
			if err := planStore.SavePlan(plan); err != nil {
				t.Fatal(err)
			}
			calls := 0
			executor := taskExecutorFunc(func(_ context.Context, current *models.PlanGraph, node *models.TaskNode) (*models.TaskExecutionResult, error) {
				calls++
				if networkAccessApproved(current, node) {
					t.Error("offline task reused an old approval")
				}
				return &models.TaskExecutionResult{Status: models.StatusCompleted}, nil
			})
			runner := NewScheduler(planStore, executor, &NoopEventPublisher{}, 1)
			result, err := runner.ExecuteTask(context.Background(), plan.ID, task.ID)
			if err != nil || result == nil || result.Status != models.StatusCompleted || calls != 1 {
				t.Fatalf("result=%#v calls=%d err=%v", result, calls, err)
			}
			stored, err := planStore.GetPlan(plan.ID)
			if err != nil || len(stored.RuntimeActions) != 1 {
				t.Fatalf("unexpected runtime actions after offline execution, plan=%#v err=%v", stored, err)
			}
		})
	}
}

func TestManualExecutionRequestsNetworkBeforeRunner(t *testing.T) {
	plan := networkGateTestPlan()
	task := plan.Nodes[0]
	task.Type = "execute_code"
	task.Inputs = map[string]any{"network_access": true}
	planStore := store.NewMemoryPlanStore()
	if err := planStore.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	calls := 0
	executor := taskExecutorFunc(func(_ context.Context, current *models.PlanGraph, node *models.TaskNode) (*models.TaskExecutionResult, error) {
		calls++
		if !networkAccessApproved(current, node) {
			t.Error("runner did not receive the task's network approval")
		}
		return &models.TaskExecutionResult{Status: models.StatusCompleted}, nil
	})
	runner := NewScheduler(planStore, executor, &NoopEventPublisher{}, 1)
	_, err := runner.ExecuteTask(context.Background(), plan.ID, task.ID)
	if !errors.Is(err, ErrTaskAwaitingRuntimeApproval) || calls != 0 {
		t.Fatalf("calls=%d err=%v, want approval before dispatch", calls, err)
	}
	if err := planStore.UpdatePlan(plan.ID, func(current *models.PlanGraph) error {
		action := findRuntimeAction(current, task.ID, models.RuntimeActionNetworkAccess)
		if action == nil || action.Status != models.RuntimeActionPending {
			t.Fatalf("want pending runtime action, got %#v", action)
		}
		action.Status = models.RuntimeActionApproved
		current.Status = models.StatusPending
		current.Nodes[0].Status = models.StatusPending
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.ExecuteTask(context.Background(), plan.ID, task.ID); err != nil || calls != 1 {
		t.Fatalf("approved task calls=%d err=%v", calls, err)
	}
}

func TestOldOfflineNetworkApprovalIsCanceledBeforeTimeout(t *testing.T) {
	plan := networkGateTestPlan()
	plan.Status = models.StatusAwaitingApproval
	task := plan.Nodes[0]
	task.Type = "benchmark_dataset_audit"
	task.Status = models.StatusAwaitingApproval
	past := time.Now().Add(-48 * time.Hour)
	plan.Usage.ApprovalWaitingSince = &past
	plan.RuntimeActions = []models.RuntimeActionRequest{{
		ID: "ra-offline", TaskID: task.ID, NodeType: task.Type, Kind: models.RuntimeActionNetworkAccess,
		Details: map[string]any{"network_access": true, "task_type": task.Type},
		Status:  models.RuntimeActionPending, RequestedAt: past,
	}}
	planStore := store.NewMemoryPlanStore()
	if err := planStore.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	runner := NewScheduler(planStore, NewDefaultTaskExecutor(), &NoopEventPublisher{}, 1)
	expired, err := runner.ExpireApprovalsNow(plan.ID)
	if err != nil || expired {
		t.Fatalf("offline action was processed as an expired approval: expired=%v err=%v", expired, err)
	}
	stored, err := planStore.GetPlan(plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.StatusPending || stored.Nodes[0].Status != models.StatusPending ||
		stored.RuntimeActions[0].Status != models.RuntimeActionCanceled || stored.Usage.ApprovalWaitingSince != nil {
		t.Fatalf("plan=%s node=%s action=%s wait=%v", stored.Status, stored.Nodes[0].Status, stored.RuntimeActions[0].Status, stored.Usage.ApprovalWaitingSince)
	}
	replayed, err := planStore.ListEvents(plan.ID)
	if err != nil || len(replayed) != 1 || replayed[0].EventType != "runtime_action_resolved" {
		t.Fatalf("events=%#v err=%v", replayed, err)
	}
	if _, err := runner.ExpireApprovalsNow(plan.ID); err != nil {
		t.Fatal(err)
	}
	replayed, err = planStore.ListEvents(plan.ID)
	if err != nil || len(replayed) != 1 {
		t.Fatalf("approval cancellation must only be recorded once: events=%#v err=%v", replayed, err)
	}
}
