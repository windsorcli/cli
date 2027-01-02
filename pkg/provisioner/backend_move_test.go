package provisioner_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/provisioner"
	terraforminfra "github.com/windsorcli/cli/pkg/provisioner/terraform"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Setup
// =============================================================================

// moveFixture is a fake terraform stack that keeps a backend pointer, a local state, and a remote
// state for each component. MigrateComponentState and MigrateState copy the state toward the
// configured backend and update the pointer. Each state call is recorded in ops.
type moveFixture struct {
	prov     *provisioner.Provisioner
	mocks    *ProvisionerTestMocks
	stack    *terraforminfra.MockStack
	backend  string
	pointers map[string]string
	local    map[string]*terraforminfra.StateSnapshot
	remote   map[string]*terraforminfra.StateSnapshot
	ops      []string
	copyFn   func(*terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot
}

// setupMoveFixture returns a moveFixture on the configured backend type. The cluster is reachable.
func setupMoveFixture(t *testing.T, backend string) *moveFixture {
	t.Helper()
	f := &moveFixture{
		mocks:    setupProvisionerMocks(t),
		stack:    terraforminfra.NewMockStack(),
		backend:  backend,
		pointers: map[string]string{},
		local:    map[string]*terraforminfra.StateSnapshot{},
		remote:   map[string]*terraforminfra.StateSnapshot{},
		copyFn: func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			c := *s
			return &c
		},
	}
	mockCH := f.mocks.ConfigHandler.(*config.MockConfigHandler)
	baseGetString := mockCH.GetStringFunc
	mockCH.GetStringFunc = func(key string, defaultValue ...string) string {
		if key == "terraform.backend.type" {
			return f.backend
		}
		return baseGetString(key, defaultValue...)
	}
	mockCH.SetFunc = func(key string, value any) error {
		if key == "terraform.backend.type" {
			f.backend = value.(string)
		}
		return nil
	}
	migrate := func(id string) {
		f.ops = append(f.ops, fmt.Sprintf("migrate:%s@%s", id, f.backend))
		if f.backend == "local" {
			if f.remote[id] != nil {
				f.local[id] = f.copyFn(f.remote[id])
			}
		} else if f.local[id] != nil {
			f.remote[id] = f.copyFn(f.local[id])
		}
		f.pointers[id] = f.backend
	}
	f.stack.BackendPointerTypeFunc = func(id string) (string, error) { return f.pointers[id], nil }
	f.stack.HoldBackendPointerFunc = func(_ *blueprintv1alpha1.Blueprint, id string) (func(bool) error, error) {
		held := f.pointers[id]
		return func(moved bool) error {
			if !moved {
				f.pointers[id] = held
			}
			return nil
		}, nil
	}
	f.stack.HasLocalStateWithResourcesFunc = func(id string) (bool, error) {
		return f.local[id] != nil && f.local[id].Resources > 0, nil
	}
	f.stack.HasRemoteStateFunc = func(_ *blueprintv1alpha1.Blueprint, id string) (bool, error) {
		return f.remote[id] != nil, nil
	}
	f.stack.LocalStateSnapshotFunc = func(id string) (*terraforminfra.StateSnapshot, error) { return f.local[id], nil }
	f.stack.StateSnapshotFunc = func(_ *blueprintv1alpha1.Blueprint, id string) (*terraforminfra.StateSnapshot, error) {
		return f.remote[id], nil
	}
	f.stack.InitComponentFunc = func(_ *blueprintv1alpha1.Blueprint, id string) error {
		f.pointers[id] = f.backend
		return nil
	}
	f.stack.MigrateComponentStateFunc = func(_ *blueprintv1alpha1.Blueprint, id string) error {
		migrate(id)
		return nil
	}
	f.stack.MigrateStateFunc = func(bp *blueprintv1alpha1.Blueprint) ([]string, error) {
		for _, c := range bp.TerraformComponents {
			migrate(c.GetID())
		}
		return nil, nil
	}
	f.stack.RemoveLocalStateFunc = func(id string) error {
		f.ops = append(f.ops, "remove:"+id)
		delete(f.local, id)
		return nil
	}
	f.stack.UpFunc = func(bp *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
		var ids []string
		for _, c := range bp.TerraformComponents {
			ids = append(ids, c.GetID())
		}
		f.ops = append(f.ops, fmt.Sprintf("up:%s@%s", strings.Join(ids, ","), f.backend))
		return false, nil
	}
	f.prov = provisioner.NewProvisioner(f.mocks.Runtime, f.mocks.BlueprintHandler, &provisioner.Provisioner{
		TerraformStack:    f.stack,
		KubernetesManager: f.mocks.KubernetesManager,
	})
	return f
}

// snapshot returns a state snapshot with the given lineage, serial 5, and 3 resources.
func snapshot(lineage string) *terraforminfra.StateSnapshot {
	return &terraforminfra.StateSnapshot{Lineage: lineage, Serial: 5, Resources: 3, Digest: "d-" + lineage}
}

// componentsBlueprint returns a blueprint with one terraform component for each path.
func componentsBlueprint(paths ...string) *blueprintv1alpha1.Blueprint {
	bp := &blueprintv1alpha1.Blueprint{}
	for _, p := range paths {
		bp.TerraformComponents = append(bp.TerraformComponents, blueprintv1alpha1.TerraformComponent{Path: p})
	}
	return bp
}

// captureMessages runs fn with a presenter context and returns its info and warning messages.
func captureMessages(t *testing.T, fn func(ctx context.Context)) (info, warn string) {
	t.Helper()
	rec := &eventRecorder{}
	fn(presenter.NewContext(context.Background(), rec))
	var infos, warns []string
	for _, e := range rec.events {
		if e.Kind != presenter.KindMessage {
			continue
		}
		if e.Level == slog.LevelWarn {
			warns = append(warns, e.Message)
		} else {
			infos = append(infos, e.Message)
		}
	}
	return strings.Join(infos, "\n"), strings.Join(warns, "\n")
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProvisioner_PendingBackendMove(t *testing.T) {
	t.Run("ListsTheComponentsWhoseStateIsInTheOldBackend", func(t *testing.T) {
		// Given a kubernetes backend, two components with local state, and one new component
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["cluster"], f.local["cluster"] = "local", snapshot("a")
		f.local["cni"] = snapshot("b")

		// When PendingBackendMove is called
		move, err := f.prov.PendingBackendMove(componentsBlueprint("cluster", "backend", "cni"))

		// Then it names the move and the two components
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []provisioner.ComponentMove{{ID: "cluster", From: "local"}, {ID: "cni", From: "local"}}
		if move == nil || move.To != "kubernetes" || !slices.Equal(move.Components, want) {
			t.Errorf("Expected a local to kubernetes move of cluster and cni, got %+v", move)
		}
	})

	t.Run("RecordsTheSourceOfEachComponent", func(t *testing.T) {
		// Given an s3 backend, one component with local state, and one with state in the cluster
		f := setupMoveFixture(t, "s3")
		f.pointers["cluster"], f.local["cluster"] = "local", snapshot("a")
		f.pointers["cni"] = "kubernetes"

		// When PendingBackendMove is called
		move, err := f.prov.PendingBackendMove(componentsBlueprint("cluster", "cni"))

		// Then each component keeps its own source, and Sources names both
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []provisioner.ComponentMove{{ID: "cluster", From: "local"}, {ID: "cni", From: "kubernetes"}}
		if move == nil || !slices.Equal(move.Components, want) || !slices.Equal(move.Sources(), []string{"local", "kubernetes"}) {
			t.Errorf("Expected sources local and kubernetes, got %+v", move)
		}
	})

	t.Run("ReturnsNilWhenEveryPointerNamesTheConfiguredBackend", func(t *testing.T) {
		// Given pointers that match the configured backend
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["cluster"], f.remote["cluster"] = "kubernetes", snapshot("a")

		// When PendingBackendMove is called
		move, err := f.prov.PendingBackendMove(componentsBlueprint("cluster"))

		// Then no move is pending
		if err != nil || move != nil {
			t.Errorf("Expected no move and no error, got %+v, %v", move, err)
		}
	})

	t.Run("IgnoresALocalPointerWithNoLocalState", func(t *testing.T) {
		// Given a local pointer and no local state file
		f := setupMoveFixture(t, "s3")
		f.pointers["network"] = "local"

		// When PendingBackendMove is called
		move, err := f.prov.PendingBackendMove(componentsBlueprint("network"))

		// Then no move is pending
		if err != nil || move != nil {
			t.Errorf("Expected no move and no error, got %+v, %v", move, err)
		}
	})
}

func TestProvisioner_Up_BackendMove(t *testing.T) {
	t.Run("MovesEveryComponentFromLocalToKubernetes", func(t *testing.T) {
		// Given a kubernetes backend declared by a backend component, and local state for the others
		f := setupMoveFixture(t, "kubernetes")
		for _, id := range []string{"pki", "cluster", "cni", "flux"} {
			f.pointers[id], f.local[id] = "local", snapshot(id)
		}
		bp := componentsBlueprint("pki", "cluster", "backend", "cni", "flux")
		bp.Backend = "backend"

		// When Up is called
		if _, err := f.prov.Up(context.Background(), bp); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then every state is in the cluster, no local file is left, and the rest applies after the move
		for _, id := range []string{"pki", "cluster", "cni", "flux"} {
			if f.remote[id] == nil || f.remote[id].Lineage != id {
				t.Errorf("Expected the state of %s in the cluster, got %+v", id, f.remote[id])
			}
			if f.local[id] != nil {
				t.Errorf("Expected no local state for %s, got %+v", id, f.local[id])
			}
			if f.pointers[id] != "kubernetes" {
				t.Errorf("Expected the pointer of %s to name kubernetes, got %q", id, f.pointers[id])
			}
		}
		last := f.ops[len(f.ops)-1]
		if last != "up:cni,flux@kubernetes" {
			t.Errorf("Expected the last operation to apply cni and flux on kubernetes, got %v", f.ops)
		}
		if slices.Index(f.ops, "migrate:cni@kubernetes") > slices.Index(f.ops, last) {
			t.Errorf("Expected cni to move before the apply, got %v", f.ops)
		}
	})

	t.Run("MovesEveryComponentFromKubernetesToLocal", func(t *testing.T) {
		// Given a local backend and state in the cluster for two components
		f := setupMoveFixture(t, "local")
		for _, id := range []string{"cluster", "cni"} {
			f.pointers[id], f.remote[id] = "kubernetes", snapshot(id)
		}

		// When Up is called
		var err error
		info, _ := captureMessages(t, func(ctx context.Context) {
			_, err = f.prov.Up(ctx, componentsBlueprint("cluster", "cni"))
		})

		// Then each state is in a local file before the apply, and the cluster copy stays
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		for _, id := range []string{"cluster", "cni"} {
			if f.local[id] == nil || f.local[id].Lineage != id {
				t.Errorf("Expected local state for %s, got %+v", id, f.local[id])
			}
			if f.remote[id] == nil {
				t.Errorf("Expected the cluster copy of %s to stay", id)
			}
		}
		if f.ops[len(f.ops)-1] != "up:cluster,cni@local" {
			t.Errorf("Expected the apply after the moves, got %v", f.ops)
		}
		if !strings.Contains(info, "Secrets stay in the cluster") {
			t.Errorf("Expected a message that the Secrets stay, got %q", info)
		}
	})

	t.Run("ResumesAnInterruptedMove", func(t *testing.T) {
		// Given one moved component that kept its local file, one with a newer remote state, and one not moved
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["cluster"], f.remote["cluster"], f.local["cluster"] = "kubernetes", snapshot("a"), snapshot("a")
		f.pointers["cni"], f.remote["cni"], f.local["cni"] = "kubernetes", snapshot("b"), snapshot("b")
		f.remote["cni"].Serial, f.remote["cni"].Resources = 9, 7
		f.pointers["flux"], f.local["flux"] = "local", snapshot("c")

		// When Up is called
		var err error
		_, warn := captureMessages(t, func(ctx context.Context) {
			_, err = f.prov.Up(ctx, componentsBlueprint("cluster", "cni", "flux"))
		})

		// Then the matching file goes, the older file stays with a warning, and the rest moves
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.local["cluster"] != nil {
			t.Errorf("Expected the local file of cluster to go, got %+v", f.local["cluster"])
		}
		if f.local["cni"] == nil || !strings.Contains(warn, `"cni" is newer than its local state file`) {
			t.Errorf("Expected the local file of cni to stay with a warning, got %+v, %q", f.local["cni"], warn)
		}
		if f.remote["flux"] == nil || f.local["flux"] != nil {
			t.Errorf("Expected flux to move, got remote %+v local %+v", f.remote["flux"], f.local["flux"])
		}
	})

	t.Run("RefusesWhenTheClusterIsUnreachable", func(t *testing.T) {
		// Given a move out of the cluster and a cluster that does not answer
		f := setupMoveFixture(t, "local")
		f.pointers["cluster"], f.remote["cluster"] = "kubernetes", snapshot("a")
		f.mocks.KubernetesManager.WaitForKubernetesHealthyFunc = func(context.Context, string, func(string), ...string) error {
			return fmt.Errorf("connection refused")
		}

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("cluster"))

		// Then Up refuses before any state operation or apply
		if err == nil || !strings.Contains(err.Error(), "cannot reach the cluster") {
			t.Fatalf("Expected an unreachable cluster error, got %v", err)
		}
		if len(f.ops) != 0 {
			t.Errorf("Expected no operation, got %v", f.ops)
		}
	})

	t.Run("RefusesWhenALaterComponentReadsAnUnreachableCluster", func(t *testing.T) {
		// Given an s3 backend, a first component on local state, a second on cluster state, and no cluster
		f := setupMoveFixture(t, "s3")
		f.pointers["cluster"], f.local["cluster"] = "local", snapshot("a")
		f.pointers["cni"], f.remote["cni"] = "kubernetes", snapshot("b")
		f.mocks.KubernetesManager.WaitForKubernetesHealthyFunc = func(context.Context, string, func(string), ...string) error {
			return fmt.Errorf("connection refused")
		}

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("cluster", "cni"))

		// Then Up refuses before any state operation and names the kubernetes source
		if err == nil || !strings.Contains(err.Error(), "from the kubernetes backend to the s3 backend") {
			t.Fatalf("Expected an unreachable cluster error for the kubernetes source, got %v", err)
		}
		if len(f.ops) != 0 {
			t.Errorf("Expected no operation, got %v", f.ops)
		}
	})

	t.Run("StopsAndKeepsTheSourceWhenTheCopyDoesNotMatch", func(t *testing.T) {
		// Given a copy that loses a resource
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["cni"], f.local["cni"] = "local", snapshot("a")
		f.copyFn = func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			c := *s
			c.Resources--
			return &c
		}

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("cni"))

		// Then Up fails, keeps the local file, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("Expected a mismatch error, got %v", err)
		}
		if f.local["cni"] == nil {
			t.Error("Expected the local file to stay")
		}
		for _, op := range f.ops {
			if strings.HasPrefix(op, "up:") || strings.HasPrefix(op, "remove:") {
				t.Errorf("Expected no apply and no removal, got %v", f.ops)
			}
		}
	})
}

func TestProvisioner_Up_BackendMoveUnfinished(t *testing.T) {
	// short returns a copy of s with one resource less.
	short := func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
		c := *s
		c.Resources--
		return &c
	}
	applied := func(f *moveFixture) bool {
		return slices.ContainsFunc(f.ops, func(op string) bool { return strings.HasPrefix(op, "up:") })
	}

	t.Run("MovesTheStateAgainAfterAFailedMove", func(t *testing.T) {
		lost := func(*terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot { return nil }
		for _, tc := range []struct {
			name, from, to string
			badCopy        func(*terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot
		}{
			{"LocalShort", "local", "s3", short},
			{"LocalLost", "local", "s3", lost},
			{"RemoteShort", "kubernetes", "local", short},
			{"RemoteLost", "kubernetes", "local", lost},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Given a move whose copy does not match
				f := setupMoveFixture(t, tc.to)
				source := f.remote
				if tc.from == "local" {
					source = f.local
				}
				f.pointers["cni"], source["cni"] = tc.from, snapshot("a")
				goodCopy := f.copyFn
				f.copyFn = tc.badCopy

				// When Up runs twice
				for range 2 {
					// Then each run stops before the apply and the pointer still names the source
					if _, err := f.prov.Up(context.Background(), componentsBlueprint("cni")); err == nil {
						t.Fatal("Expected an error")
					}
					if applied(f) || f.pointers["cni"] != tc.from {
						t.Fatalf("Expected no apply and the pointer on %s, got %v, %s", tc.from, f.ops, f.pointers["cni"])
					}
				}

				// And when the copy works again, Up moves the state and applies
				f.copyFn = goodCopy
				if _, err := f.prov.Up(context.Background(), componentsBlueprint("cni")); err != nil {
					t.Fatalf("Expected no error, got %v", err)
				}
				if !applied(f) || f.pointers["cni"] != tc.to {
					t.Errorf("Expected an apply on %s, got %v, %s", tc.to, f.ops, f.pointers["cni"])
				}
			})
		}
	})

	t.Run("RestoresThePointerWhenTheMigrationFails", func(t *testing.T) {
		// Given a migration that changes the pointer and then fails
		f := setupMoveFixture(t, "s3")
		f.pointers["cni"], f.local["cni"] = "local", snapshot("a")
		f.stack.MigrateComponentStateFunc = func(_ *blueprintv1alpha1.Blueprint, id string) error {
			f.pointers[id] = "s3"
			return fmt.Errorf("connection reset")
		}

		// When Up runs
		_, err := f.prov.Up(context.Background(), componentsBlueprint("cni"))

		// Then it fails and the pointer names local again
		if err == nil || !strings.Contains(err.Error(), "connection reset") || f.pointers["cni"] != "local" {
			t.Errorf("Expected the migration error and a local pointer, got %v, %s", err, f.pointers["cni"])
		}
	})

	t.Run("MovesALocalStateThatThePointerNoLongerNames", func(t *testing.T) {
		for name, run := range map[string]func(f *moveFixture) error{
			"Up": func(f *moveFixture) error {
				_, err := f.prov.Up(context.Background(), componentsBlueprint("cni"))
				return err
			},
			"Apply": func(f *moveFixture) error {
				return f.prov.Apply(context.Background(), componentsBlueprint("cni"), "cni")
			},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a pointer on s3, no s3 state, and the state still in the local file
				f := setupMoveFixture(t, "s3")
				f.pointers["cni"], f.local["cni"] = "s3", snapshot("a")

				// When the component applies
				err := run(f)

				// Then the state moves first
				if err != nil || f.remote["cni"] == nil || f.local["cni"] != nil {
					t.Errorf("Expected the state on s3, got %v, remote %+v, local %+v", err, f.remote["cni"], f.local["cni"])
				}
			})
		}
	})

	t.Run("IgnoresALocalStateThatAVerifiedMoveLeft", func(t *testing.T) {
		// Given a move to s3 whose local state file can't be removed
		f := setupMoveFixture(t, "s3")
		f.pointers["cni"], f.local["cni"] = "local", snapshot("a")
		marked := map[string]bool{}
		f.stack.RemoveLocalStateFunc = func(string) error { return fmt.Errorf("file is locked") }
		f.stack.MarkLocalStateMovedFunc = func(id string) error {
			marked[id] = true
			return nil
		}
		f.stack.LocalStateMovedFunc = func(id string) (bool, error) { return marked[id], nil }
		if _, err := f.prov.Up(context.Background(), componentsBlueprint("cni")); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When Up runs again after the s3 state changed under a new lineage
		f.remote["cni"] = &terraforminfra.StateSnapshot{Lineage: "b", Serial: 2, Resources: 4, Digest: "d-b"}
		var err error
		_, warn := captureMessages(t, func(ctx context.Context) { _, err = f.prov.Up(ctx, componentsBlueprint("cni")) })

		// Then it only warns about the file
		if err != nil || !strings.Contains(warn, "file is locked") {
			t.Errorf("Expected a warning, got %v, %q", err, warn)
		}
	})

	t.Run("MovesAMarkedLocalStateWhenTheBackendIsEmpty", func(t *testing.T) {
		// Given a local state that an earlier move left, and an s3 backend that lost its copy
		f := setupMoveFixture(t, "s3")
		f.pointers["cni"], f.local["cni"] = "s3", snapshot("a")
		f.stack.LocalStateMovedFunc = func(string) (bool, error) { return true, nil }

		// When Up runs
		_, err := f.prov.Up(context.Background(), componentsBlueprint("cni"))

		// Then the state is on s3 again
		if err != nil || f.remote["cni"] == nil {
			t.Errorf("Expected the state on s3, got %v, %+v", err, f.remote["cni"])
		}
	})

	t.Run("StopsWhenTheLocalStateDiffers", func(t *testing.T) {
		for name, remote := range map[string]*terraforminfra.StateSnapshot{
			"AnotherLineage": snapshot("b"),
			"ShortCopy":      short(snapshot("a")),
			"NoResources":    {Lineage: "b", Serial: 1},
		} {
			t.Run(name, func(t *testing.T) {
				// Given a pointer on s3 and a local state that differs from the s3 state
				f := setupMoveFixture(t, "s3")
				f.pointers["cni"], f.local["cni"], f.remote["cni"] = "s3", snapshot("a"), remote

				// When Up and Apply run
				_, upErr := f.prov.Up(context.Background(), componentsBlueprint("cni"))
				applyErr := f.prov.Apply(context.Background(), componentsBlueprint("cni"), "cni")

				// Then both stop and say how to choose a state
				for _, err := range []error{upErr, applyErr} {
					if we := werror.Find(err); we == nil || !strings.Contains(err.Error(), "does not match") || !strings.Contains(we.Remediation, "To keep the local state") {
						t.Errorf("Expected a mismatch error with a remediation, got %v", err)
					}
				}
				if applied(f) || f.local["cni"] == nil {
					t.Errorf("Expected no apply and the local file kept, got %v", f.ops)
				}
			})
		}
	})
}

func TestProvisioner_Up_BackendMoveMismatchReport(t *testing.T) {
	cases := []struct {
		name string
		copy func(*terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot
		want string
	}{
		{"CopyReadsBackEmpty", func(*terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot { return nil }, "kubernetes: read back empty"},
		{"CopyHasLowerSerial", func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			c := *s
			c.Serial--
			c.Digest = "d-other"
			return &c
		}, "kubernetes: lineage a, serial 4, 3 resources, content d-other"},
		{"CopyHasOtherLineage", func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			c := *s
			c.Lineage, c.Digest = "b", "d-b"
			return &c
		}, "kubernetes: lineage b, serial 5, 3 resources, content d-b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a copy that differs from the local source
			f := setupMoveFixture(t, "kubernetes")
			f.pointers["cni"], f.local["cni"] = "local", snapshot("a")
			f.copyFn = tc.copy

			// When Up is called
			_, err := f.prov.Up(context.Background(), componentsBlueprint("cni"))

			// Then the error reports both states
			if err == nil {
				t.Fatal("Expected a mismatch error")
			}
			for _, want := range []string{"local: lineage a, serial 5, 3 resources, content d-a", tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Expected %q in %q", want, err.Error())
				}
			}
		})
	}
}

func TestProvisioner_Up_BackendMoveNewLineage(t *testing.T) {
	// Given a copy with a new lineage and serial 1 but the same content, as terraform writes to an empty s3 key
	f := setupMoveFixture(t, "s3")
	f.pointers["backend"], f.local["backend"] = "local", snapshot("a")
	f.copyFn = func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
		c := *s
		c.Lineage, c.Serial = "new", 1
		return &c
	}

	// When Up is called
	_, err := f.prov.Up(context.Background(), componentsBlueprint("backend"))

	// Then the move passes and removes the local file
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	if f.local["backend"] != nil {
		t.Error("Expected the local file to be removed")
	}
}

func TestProvisioner_Up_BackendMoveLowerSerial(t *testing.T) {
	t.Run("PassesWhenTheContentMatches", func(t *testing.T) {
		// Given a copy with the same lineage and content but a lower serial, as terraform leaves a destination that already holds the content
		f := setupMoveFixture(t, "gcs")
		f.pointers["backend"], f.local["backend"] = "local", snapshot("a")
		f.copyFn = func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			c := *s
			c.Serial -= 2
			return &c
		}

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("backend"))

		// Then the move passes and removes the local file
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.local["backend"] != nil {
			t.Error("Expected the local file to be removed")
		}
	})

	t.Run("FailsWhenTheContentDiffers", func(t *testing.T) {
		// Given a copy with the same lineage, a lower serial, and other content
		f := setupMoveFixture(t, "gcs")
		f.pointers["backend"], f.local["backend"] = "local", snapshot("a")
		f.copyFn = func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			c := *s
			c.Serial -= 2
			c.Digest = "d-other"
			return &c
		}

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("backend"))

		// Then the move fails and keeps the local file
		if err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("Expected a mismatch error, got %v", err)
		}
		if f.local["backend"] == nil {
			t.Error("Expected the local file to stay")
		}
	})
}

func TestProvisioner_Up_BackendMoveDestinationState(t *testing.T) {
	t.Run("KeepsANewerRemoteStateWithTheSameLineage", func(t *testing.T) {
		// Given a stale local pointer and a remote state with the same lineage and a higher serial
		f := setupMoveFixture(t, "s3")
		f.pointers["network"], f.local["network"] = "local", snapshot("a")
		remote := snapshot("a")
		remote.Serial, remote.Digest = 7, "d-newer"
		f.remote["network"] = remote

		// When Up is called
		var err error
		_, warn := captureMessages(t, func(ctx context.Context) {
			_, err = f.prov.Up(ctx, componentsBlueprint("network"))
		})

		// Then Up copies nothing, keeps both states, and warns about the local state
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if slices.Contains(f.ops, "migrate:network@s3") {
			t.Errorf("Expected no migrate, got %v", f.ops)
		}
		if f.remote["network"] != remote {
			t.Errorf("Expected the remote state to stay, got %+v", f.remote["network"])
		}
		if f.local["network"] == nil {
			t.Error("Expected the local state to stay")
		}
		if !strings.Contains(warn, "does not copy the local state") {
			t.Errorf("Expected a warning about the local state, got %q", warn)
		}
	})

	t.Run("KeepsARemoteStateWithTheSameLineageAndSerial", func(t *testing.T) {
		// Given a stale local pointer and a remote state with the same lineage and serial
		f := setupMoveFixture(t, "s3")
		f.pointers["network"], f.local["network"] = "local", snapshot("a")
		f.remote["network"] = snapshot("a")

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up copies nothing and keeps the local state
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if slices.Contains(f.ops, "migrate:network@s3") || f.local["network"] == nil {
			t.Errorf("Expected no migrate and the local state kept, got %v", f.ops)
		}
	})

	t.Run("KeepsALargerRemoteStateWithTheSameLineageAndSerial", func(t *testing.T) {
		// Given a remote state with the serial of the local state and more resources
		f := setupMoveFixture(t, "s3")
		f.pointers["network"], f.local["network"] = "local", snapshot("a")
		f.remote["network"] = snapshot("a")
		f.remote["network"].Resources = 9

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then the remote state keeps its resources
		if err != nil || f.remote["network"].Resources != 9 {
			t.Errorf("Expected the remote state kept, got %+v, %v", f.remote["network"], err)
		}
	})

	t.Run("CopiesOverAnOlderRemoteStateWithTheSameLineage", func(t *testing.T) {
		// Given a local pointer and a remote state with the same lineage and a lower serial
		f := setupMoveFixture(t, "s3")
		f.pointers["network"], f.local["network"] = "local", snapshot("a")
		remote := snapshot("a")
		remote.Serial = 2
		f.remote["network"] = remote

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up copies the local state and removes the local file
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.remote["network"].Serial != 5 || f.local["network"] != nil {
			t.Errorf("Expected the local state copied and removed, got remote %+v, ops %v", f.remote["network"], f.ops)
		}
	})

	t.Run("StopsWhenTheRemoteStateHasAnotherLineage", func(t *testing.T) {
		// Given a local pointer and a remote state with resources and another lineage
		f := setupMoveFixture(t, "s3")
		f.pointers["network"], f.local["network"] = "local", snapshot("a")
		remote := snapshot("b")
		f.remote["network"] = remote

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up stops, copies nothing, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "another lineage") {
			t.Fatalf("Expected a lineage error, got %v", err)
		}
		if len(f.ops) != 0 {
			t.Errorf("Expected no migrate and no apply, got %v", f.ops)
		}
		if f.remote["network"] != remote || f.local["network"] == nil {
			t.Error("Expected both states to stay")
		}
	})

	t.Run("MovesWhenTheRemoteStateIsEmpty", func(t *testing.T) {
		// Given a local pointer and a remote state with no resources and another lineage
		f := setupMoveFixture(t, "s3")
		f.pointers["network"], f.local["network"] = "local", snapshot("a")
		f.remote["network"] = &terraforminfra.StateSnapshot{Lineage: "empty", Serial: 1}

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up copies the local state and removes the local file
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.remote["network"].Lineage != "a" || f.local["network"] != nil {
			t.Errorf("Expected the local state copied and removed, got remote %+v, ops %v", f.remote["network"], f.ops)
		}
	})

	t.Run("RefusesLocalStateWithNoPointerWhenTheRemoteHasAnotherLineage", func(t *testing.T) {
		// Given local state with no backend pointer and a remote state with resources and another lineage
		f := setupMoveFixture(t, "s3")
		f.local["network"] = snapshot("a")
		remote := snapshot("b")
		f.remote["network"] = remote

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up stops, copies nothing, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "another lineage") {
			t.Fatalf("Expected a lineage error, got %v", err)
		}
		if len(f.ops) != 0 {
			t.Errorf("Expected no migrate and no apply, got %v", f.ops)
		}
		if f.remote["network"] != remote || f.local["network"] == nil {
			t.Error("Expected both states to stay")
		}
	})

	t.Run("KeepsANewerRemoteStateWithNoPointer", func(t *testing.T) {
		// Given local state with no backend pointer and a remote state with the same lineage and a higher serial
		f := setupMoveFixture(t, "s3")
		f.local["network"] = snapshot("a")
		remote := snapshot("a")
		remote.Serial, remote.Digest = 7, "d-newer"
		f.remote["network"] = remote

		// When Up is called
		var err error
		_, warn := captureMessages(t, func(ctx context.Context) {
			_, err = f.prov.Up(ctx, componentsBlueprint("network"))
		})

		// Then Up copies nothing, keeps the remote state, and warns about the local state
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if slices.Contains(f.ops, "migrate:network@s3") || f.remote["network"] != remote {
			t.Errorf("Expected no migrate, got remote %+v, ops %v", f.remote["network"], f.ops)
		}
		if !strings.Contains(warn, "does not copy the local state") {
			t.Errorf("Expected a warning about the local state, got %q", warn)
		}
	})

	t.Run("CopiesOverAnOlderRemoteStateWithNoPointer", func(t *testing.T) {
		// Given local state with no backend pointer and a remote state with the same lineage and a lower serial
		f := setupMoveFixture(t, "s3")
		f.local["network"] = snapshot("a")
		remote := snapshot("a")
		remote.Serial = 2
		f.remote["network"] = remote

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up copies the local state and removes the local file
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.remote["network"].Serial != 5 || f.local["network"] != nil {
			t.Errorf("Expected the local state copied and removed, got remote %+v, ops %v", f.remote["network"], f.ops)
		}
	})

	t.Run("MovesLocalStateWithNoPointerWhenTheRemoteHasNoResources", func(t *testing.T) {
		// Given local state with no backend pointer and a remote state with no resources and another lineage
		f := setupMoveFixture(t, "s3")
		f.local["network"] = snapshot("a")
		f.remote["network"] = &terraforminfra.StateSnapshot{Lineage: "empty", Serial: 1}

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up copies the local state and removes the local file
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.remote["network"].Lineage != "a" || f.local["network"] != nil {
			t.Errorf("Expected the local state copied and removed, got remote %+v, ops %v", f.remote["network"], f.ops)
		}
	})

	t.Run("MovesLocalStateWithNoPointerWhenTheRemoteIsEmpty", func(t *testing.T) {
		// Given local state with no backend pointer and no remote state
		f := setupMoveFixture(t, "s3")
		f.local["network"] = snapshot("a")

		// When Up is called
		_, err := f.prov.Up(context.Background(), componentsBlueprint("network"))

		// Then Up copies the local state and removes the local file
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if f.remote["network"] == nil || f.remote["network"].Lineage != "a" || f.local["network"] != nil {
			t.Errorf("Expected the local state copied and removed, got remote %+v, ops %v", f.remote["network"], f.ops)
		}
	})
}

func TestProvisioner_Apply_BackendMove(t *testing.T) {
	t.Run("RefusesAComponentWithAPendingMove", func(t *testing.T) {
		// Given a component whose state is still local on a kubernetes backend
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["cni"], f.local["cni"] = "local", snapshot("a")
		applied := false
		f.stack.ApplyFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			applied = true
			return nil
		}

		// When Apply is called for that component
		err := f.prov.Apply(context.Background(), componentsBlueprint("cni"), "cni")

		// Then Apply refuses and points to windsor apply
		if err == nil || !strings.Contains(err.Error(), "in the local backend") {
			t.Fatalf("Expected a pending move error, got %v", err)
		}
		if applied {
			t.Error("Expected no terraform apply")
		}
	})
}

func TestProvisioner_PlanTerraformSummary_BackendMove(t *testing.T) {
	t.Run("PlansEachComponentAgainstTheBackendThatHoldsItsState", func(t *testing.T) {
		// Given a kubernetes backend with two components still on local state and one new component
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["cluster"], f.local["cluster"] = "local", snapshot("a")
		f.pointers["cni"], f.local["cni"] = "local", snapshot("b")
		var calls []string
		f.stack.PlanSummaryFunc = func(bp *blueprintv1alpha1.Blueprint) []terraforminfra.TerraformComponentPlan {
			var out []terraforminfra.TerraformComponentPlan
			for _, c := range bp.TerraformComponents {
				calls = append(calls, fmt.Sprintf("%s@%s", c.GetID(), f.backend))
				out = append(out, terraforminfra.TerraformComponentPlan{ComponentID: c.GetID()})
			}
			return out
		}

		// When PlanTerraformSummary is called
		summary, err := f.prov.PlanTerraformSummary(componentsBlueprint("cluster", "backend", "cni"))

		// Then each component plans against its state backend, in blueprint order, and nothing moves
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := []string{"cluster@local", "backend@kubernetes", "cni@local"}; !slices.Equal(calls, want) {
			t.Errorf("Expected plans %v, got %v", want, calls)
		}
		var ids []string
		for _, r := range summary.Terraform {
			ids = append(ids, r.ComponentID)
		}
		if !slices.Equal(ids, []string{"cluster", "backend", "cni"}) {
			t.Errorf("Expected the summary in blueprint order, got %v", ids)
		}
		if f.backend != "kubernetes" || len(f.ops) != 0 || f.remote["cluster"] != nil {
			t.Errorf("Expected no move and the backend type restored, got backend %q ops %v", f.backend, f.ops)
		}
	})

	t.Run("RefusesToReadAnUnreachableCluster", func(t *testing.T) {
		// Given state in a cluster that does not answer and a local backend
		f := setupMoveFixture(t, "local")
		f.pointers["cluster"], f.remote["cluster"] = "kubernetes", snapshot("a")
		f.mocks.KubernetesManager.WaitForKubernetesHealthyFunc = func(context.Context, string, func(string), ...string) error {
			return fmt.Errorf("connection refused")
		}

		// When PlanTerraformSummary is called
		_, err := f.prov.PlanTerraformSummary(componentsBlueprint("cluster"))

		// Then the plan refuses with the unreachable cluster error
		if err == nil || !strings.Contains(err.Error(), "cannot reach the cluster") {
			t.Errorf("Expected an unreachable cluster error, got %v", err)
		}
	})
}

func TestProvisioner_Plan_BackendMove(t *testing.T) {
	t.Run("PlansOneComponentAgainstItsStateBackend", func(t *testing.T) {
		// Given a component still on local state on a kubernetes backend
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["cni"], f.local["cni"] = "local", snapshot("a")
		var planned string
		f.stack.PlanFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			planned = f.backend
			return nil
		}

		// When Plan is called for the component
		err := f.prov.Plan(componentsBlueprint("cni"), "cni")

		// Then the plan reads the local state and the backend type is restored
		if err != nil || planned != "local" || f.backend != "kubernetes" {
			t.Errorf("Expected a local plan and kubernetes after, got planned %q backend %q err %v", planned, f.backend, err)
		}
	})
}

// setupNamespaceFixture returns a moveFixture on a kubernetes backend whose configured namespace
// differs from the namespace that holds the state of every component. The blueprint declares the
// backend tier cluster and backend, then gitops and hello. The tier apply at local deletes the old
// namespace, so it removes the kubernetes state of each component that is still in it. A state read
// finds nothing in the configured namespace until a move copies the component there.
func setupNamespaceFixture(t *testing.T) (*moveFixture, *blueprintv1alpha1.Blueprint) {
	t.Helper()
	f := setupMoveFixture(t, "kubernetes")
	ids := []string{"cluster", "backend", "gitops", "hello"}
	oldNamespace := map[string]bool{}
	for _, id := range ids {
		f.pointers[id], f.remote[id] = "kubernetes", snapshot(id)
		oldNamespace[id] = true
	}
	f.stack.KubernetesNamespaceChangeFunc = func(id string) (string, bool, error) {
		if f.pointers[id] == "kubernetes" && oldNamespace[id] {
			return "system-terraform", true, nil
		}
		return "", false, nil
	}
	f.stack.HasRemoteStateFunc = func(*blueprintv1alpha1.Blueprint, string) (bool, error) {
		return false, fmt.Errorf(`namespaces "tfstate-moved" not found`)
	}
	f.stack.StateSnapshotFunc = func(_ *blueprintv1alpha1.Blueprint, id string) (*terraforminfra.StateSnapshot, error) {
		if oldNamespace[id] && f.pointers[id] != "kubernetes" {
			return nil, nil
		}
		return f.remote[id], nil
	}
	baseMigrate := f.stack.MigrateComponentStateFunc
	f.stack.MigrateComponentStateFunc = func(bp *blueprintv1alpha1.Blueprint, id string) error {
		if f.backend == "kubernetes" {
			oldNamespace[id] = false
		}
		return baseMigrate(bp, id)
	}
	f.stack.UpFunc = func(bp *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
		var applied []string
		for _, c := range bp.TerraformComponents {
			applied = append(applied, c.GetID())
		}
		f.ops = append(f.ops, fmt.Sprintf("up:%s@%s", strings.Join(applied, ","), f.backend))
		if slices.Contains(applied, "backend") && f.backend == "local" {
			for _, id := range ids {
				if f.pointers[id] == "kubernetes" && oldNamespace[id] {
					delete(f.remote, id)
				}
			}
		}
		return false, nil
	}
	bp := componentsBlueprint("cluster", "backend", "gitops", "hello")
	bp.Backend = "backend"
	return f, bp
}

func TestProvisioner_Up_KubernetesNamespaceChange(t *testing.T) {
	t.Run("KeepsTheStateOfComponentsOutsideTheBackendTier", func(t *testing.T) {
		// Given a changed namespace and a tier apply that deletes the old namespace
		f, bp := setupNamespaceFixture(t)

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then each component outside the tier has its state in the configured namespace
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		for _, id := range []string{"gitops", "hello"} {
			if f.remote[id] == nil || f.remote[id].Lineage != id {
				t.Errorf("Expected the state of %s in the kubernetes backend, got %v (ops: %v)", id, f.remote[id], f.ops)
			}
			if f.local[id] != nil {
				t.Errorf("Expected no local state for %s after the move, got %v", id, f.local[id])
			}
		}
		wantPrefix := []string{"migrate:gitops@local", "migrate:hello@local"}
		if len(f.ops) < 2 || !slices.Equal(f.ops[:2], wantPrefix) {
			t.Errorf("Expected the moves to local %v before any apply, got %v", wantPrefix, f.ops)
		}
	})

	t.Run("AppliesNothingWhenAMoveToLocalFails", func(t *testing.T) {
		// Given a changed namespace and a local copy that does not match the old state
		f, bp := setupNamespaceFixture(t)
		f.copyFn = func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			return &terraforminfra.StateSnapshot{Lineage: "other", Serial: 1, Resources: s.Resources - 1}
		}

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up names both namespaces and applies no component
		if err == nil || !strings.Contains(err.Error(), "system-terraform") {
			t.Fatalf("Expected an error that names the old namespace, got %v", err)
		}
		for _, op := range f.ops {
			if strings.HasPrefix(op, "up:") {
				t.Errorf("Expected no apply, got %v", f.ops)
			}
		}
		if f.backend != "kubernetes" {
			t.Errorf("Expected the backend type restored to kubernetes, got %q", f.backend)
		}
	})

	t.Run("MovesNothingWhenTheNamespaceIsUnchanged", func(t *testing.T) {
		// Given state in the configured namespace
		f, bp := setupNamespaceFixture(t)
		f.stack.KubernetesNamespaceChangeFunc = func(string) (string, bool, error) { return "", false, nil }

		// When Up runs
		if _, err := f.prov.Up(context.Background(), bp); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then Up moves no component outside the tier to local
		for _, op := range f.ops {
			if op == "migrate:gitops@local" || op == "migrate:hello@local" {
				t.Errorf("Expected no move to local, got %v", f.ops)
			}
		}
	})
}

func TestProvisioner_Up_KubernetesNamespaceChangeLocalDestination(t *testing.T) {
	t.Run("RefusesAMoveToLocalOntoANewerLocalState", func(t *testing.T) {
		// Given a changed namespace and a local state of gitops with the same lineage and a higher serial
		f, bp := setupNamespaceFixture(t)
		local := snapshot("gitops")
		local.Serial, local.Digest = 9, "d-newer"
		f.local["gitops"] = local

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up refuses, keeps the local state, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "newer than its kubernetes state") {
			t.Fatalf("Expected a newer local state error, got %v", err)
		}
		if f.local["gitops"] != local {
			t.Errorf("Expected the local state to stay, got %+v", f.local["gitops"])
		}
		for _, op := range f.ops {
			if op == "migrate:gitops@local" || strings.HasPrefix(op, "up:") {
				t.Errorf("Expected no move of gitops and no apply, got %v", f.ops)
			}
		}
	})

	t.Run("RefusesAMoveToLocalOntoALocalStateWithAnotherLineage", func(t *testing.T) {
		// Given a changed namespace and a local state of gitops with resources and another lineage
		f, bp := setupNamespaceFixture(t)
		f.local["gitops"] = snapshot("other")

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up refuses, names the old namespace in the remediation, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "another lineage") {
			t.Fatalf("Expected a lineage error, got %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "set terraform.backend.kubernetes.namespace back to system-terraform") {
			t.Errorf("Expected a remediation that names the old namespace, got %v", we)
		}
		for _, op := range f.ops {
			if strings.HasPrefix(op, "up:") {
				t.Errorf("Expected no apply, got %v", f.ops)
			}
		}
	})

	t.Run("MovesToLocalOverAnOlderLocalState", func(t *testing.T) {
		// Given a changed namespace and a local state of gitops with the same lineage and a lower serial
		f, bp := setupNamespaceFixture(t)
		local := snapshot("gitops")
		local.Serial = 2
		f.local["gitops"] = local

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up moves the state of gitops to the configured namespace
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Contains(f.ops, "migrate:gitops@local") {
			t.Errorf("Expected a move of gitops to local, got %v", f.ops)
		}
	})
}

// tierFixture adds a backend pointer location to the backend component of a namespace fixture. The
// pointer names the old location while stale is true. configured and old hold the state at the
// configured location and at the location in the pointer.
type tierFixture struct {
	*moveFixture
	stale      bool
	configured *terraforminfra.StateSnapshot
	old        *terraforminfra.StateSnapshot
	readErr    error
	oldReadErr error
}

// setupTierFixture returns a namespace fixture whose backend component has a stale backend pointer.
// No component outside the tier has a namespace change. ReconfigureBackend and a move of the backend
// component at the kubernetes backend type point the pointer at the configured location.
func setupTierFixture(t *testing.T) (*tierFixture, *blueprintv1alpha1.Blueprint) {
	t.Helper()
	f, bp := setupNamespaceFixture(t)
	tf := &tierFixture{moveFixture: f, stale: true}
	f.stack.KubernetesNamespaceChangeFunc = func(string) (string, bool, error) { return "", false, nil }
	f.stack.KubernetesLocationChangeFunc = func(id string) (terraforminfra.KubernetesLocation, bool, error) {
		if id == "backend" && tf.stale {
			return terraforminfra.KubernetesLocation{Namespace: "system-terraform", SecretSuffix: "backend"}, true, nil
		}
		return terraforminfra.KubernetesLocation{}, false, nil
	}
	f.stack.ConfiguredStateSnapshotFunc = func(_ *blueprintv1alpha1.Blueprint, id string) (*terraforminfra.StateSnapshot, error) {
		f.ops = append(f.ops, "read-configured:"+id)
		return tf.configured, tf.readErr
	}
	f.stack.KubernetesStateSnapshotFunc = func(_ *blueprintv1alpha1.Blueprint, id string, location terraforminfra.KubernetesLocation) (*terraforminfra.StateSnapshot, error) {
		f.ops = append(f.ops, "read-pointer:"+id+"@"+location.Namespace+"/"+location.SecretSuffix)
		return tf.old, tf.oldReadErr
	}
	f.stack.ReconfigureBackendFunc = func(_ *blueprintv1alpha1.Blueprint, id string) error {
		f.ops = append(f.ops, "reconfigure:"+id)
		tf.stale = false
		return nil
	}
	baseMigrate := f.stack.MigrateComponentStateFunc
	f.stack.MigrateComponentStateFunc = func(bp *blueprintv1alpha1.Blueprint, id string) error {
		if id == "backend" && tf.stale && f.backend == "kubernetes" {
			f.ops = append(f.ops, "migrate-location:"+id)
			tf.configured = f.copyFn(tf.old)
			tf.stale = false
			return nil
		}
		return baseMigrate(bp, id)
	}
	return tf, bp
}

// opIndex returns the index of op in ops, or -1.
func opIndex(ops []string, op string) int {
	return slices.Index(ops, op)
}

// firstApply returns the index of the first apply in ops, or len(ops) when none ran.
func firstApply(ops []string) int {
	for i, op := range ops {
		if strings.HasPrefix(op, "up:") {
			return i
		}
	}
	return len(ops)
}

func TestProvisioner_Up_BackendTierLocationChange(t *testing.T) {
	t.Run("ReconfiguresWhenTheConfiguredLocationHoldsState", func(t *testing.T) {
		// Given a stale pointer and state at the configured location
		f, bp := setupTierFixture(t)
		f.configured = snapshot("backend")
		f.old = snapshot("old")

		// When Up runs
		var err error
		info, _ := captureMessages(t, func(ctx context.Context) {
			_, err = f.prov.Up(ctx, bp)
		})

		// Then Up reconfigures before any apply and copies nothing
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		i := opIndex(f.ops, "reconfigure:backend")
		if i < 0 || i > firstApply(f.ops) {
			t.Errorf("Expected a reconfigure before any apply, got %v", f.ops)
		}
		if slices.Contains(f.ops, "migrate-location:backend") {
			t.Errorf("Expected no copy, got %v", f.ops)
		}
		if !strings.Contains(info, "namespace system-terraform") {
			t.Errorf("Expected a message that names the old location, got %q", info)
		}
	})

	t.Run("MovesTheStateWhenOnlyTheOldLocationHoldsIt", func(t *testing.T) {
		// Given a stale pointer, no state at the configured location, and state at the old location
		f, bp := setupTierFixture(t)
		f.old = snapshot("backend")

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up reads the old location it detected and moves the state before any apply
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Contains(f.ops, "read-pointer:backend@system-terraform/backend") {
			t.Errorf("Expected a read of the detected old location, got %v", f.ops)
		}
		i := opIndex(f.ops, "migrate-location:backend")
		if i < 0 || i > firstApply(f.ops) {
			t.Errorf("Expected a move before any apply, got %v", f.ops)
		}
		if slices.Contains(f.ops, "reconfigure:backend") {
			t.Errorf("Expected no reconfigure, got %v", f.ops)
		}
		if f.configured == nil || f.configured.Lineage != "backend" {
			t.Errorf("Expected the state at the configured location, got %+v", f.configured)
		}
	})

	t.Run("MovesOverAnEmptyConfiguredStateWithAnotherLineage", func(t *testing.T) {
		// Given a stale pointer, an empty state at the configured location, and state at the old location
		f, bp := setupTierFixture(t)
		f.configured = &terraforminfra.StateSnapshot{Lineage: "empty", Serial: 1}
		f.old = snapshot("backend")

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up moves the state to the configured location
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Contains(f.ops, "migrate-location:backend") {
			t.Errorf("Expected a move, got %v", f.ops)
		}
	})

	t.Run("StopsWhenTheCopyDoesNotMatch", func(t *testing.T) {
		// Given a stale pointer, state at the old location only, and a copy that loses a resource
		f, bp := setupTierFixture(t)
		f.old = snapshot("backend")
		f.copyFn = func(s *terraforminfra.StateSnapshot) *terraforminfra.StateSnapshot {
			return &terraforminfra.StateSnapshot{Lineage: "other", Serial: 1, Resources: s.Resources - 1}
		}

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up names the old location and applies nothing
		if err == nil || !strings.Contains(err.Error(), "does not match") || !strings.Contains(err.Error(), "system-terraform") {
			t.Fatalf("Expected a mismatch error that names the old location, got %v", err)
		}
		if firstApply(f.ops) != len(f.ops) {
			t.Errorf("Expected no apply, got %v", f.ops)
		}
	})

	t.Run("MovesAgainWhenTheConfiguredLocationHoldsAShortCopy", func(t *testing.T) {
		// Given a configured location where an earlier copy lost a resource
		f, bp := setupTierFixture(t)
		f.old, f.configured = snapshot("backend"), snapshot("backend")
		f.configured.Resources--

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then it copies the full state again before the apply
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if opIndex(f.ops, "migrate-location:backend") > firstApply(f.ops) || f.configured.Resources != f.old.Resources {
			t.Errorf("Expected a second move before the apply, got %v", f.ops)
		}
	})

	t.Run("StopsWhenTheConfiguredLocationCannotBeReadOnAReachableCluster", func(t *testing.T) {
		// Given a stale pointer, a reachable cluster, and a configured location that cannot be read
		f, bp := setupTierFixture(t)
		f.readErr = fmt.Errorf("connection refused")
		f.old = snapshot("backend")

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up returns a read error and neither reconfigures, moves, nor applies
		if err == nil || !strings.Contains(err.Error(), "could not read the kubernetes backend") {
			t.Fatalf("Expected a backend read error, got %v", err)
		}
		for _, op := range []string{"read-pointer:backend@system-terraform/backend", "reconfigure:backend", "migrate-location:backend"} {
			if slices.Contains(f.ops, op) {
				t.Errorf("Expected no %s, got %v", op, f.ops)
			}
		}
		if firstApply(f.ops) != len(f.ops) {
			t.Errorf("Expected no apply, got %v", f.ops)
		}
	})

	t.Run("SkipsWhenTheConfiguredLocationCannotBeReadOnAnUnreachableCluster", func(t *testing.T) {
		// Given a stale pointer, a cluster that does not answer, and a configured location that cannot be read
		f, bp := setupTierFixture(t)
		f.readErr = fmt.Errorf("connection refused")
		f.old = snapshot("backend")
		f.mocks.KubernetesManager.WaitForKubernetesHealthyFunc = func(context.Context, string, func(string), ...string) error {
			return fmt.Errorf("connection refused")
		}

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up reads no old location and neither reconfigures nor moves
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		for _, op := range []string{"read-pointer:backend@system-terraform/backend", "reconfigure:backend", "migrate-location:backend"} {
			if slices.Contains(f.ops, op) {
				t.Errorf("Expected no %s, got %v", op, f.ops)
			}
		}
	})

	t.Run("SkipsWhenTheConfiguredNamespaceDoesNotExistYet", func(t *testing.T) {
		// Given a changed namespace for the backend component that the cluster does not hold yet
		f, bp := setupTierFixture(t)
		f.readErr = fmt.Errorf(`namespaces "tfstate-moved" not found`)
		f.old = snapshot("backend")
		f.stack.KubernetesNamespaceChangeFunc = func(id string) (string, bool, error) {
			return "system-terraform", id == "backend", nil
		}

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up leaves the backend component to the backend pivot
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		for _, op := range []string{"read-pointer:backend@system-terraform/backend", "reconfigure:backend", "migrate-location:backend"} {
			if slices.Contains(f.ops, op) {
				t.Errorf("Expected no %s, got %v", op, f.ops)
			}
		}
	})

	t.Run("StopsWhenTheOldLocationCannotBeRead", func(t *testing.T) {
		// Given a stale pointer, no state at the configured location, and an old namespace that is gone
		f, bp := setupTierFixture(t)
		f.oldReadErr = fmt.Errorf(`namespaces "system-terraform" not found`)

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up names the old location, points to the backend pointer, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "namespace system-terraform") {
			t.Fatalf("Expected an error that names the old location, got %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, ".terraform/backend/terraform.tfstate") {
			t.Errorf("Expected a remediation that names the backend pointer, got %+v", we)
		}
		if firstApply(f.ops) != len(f.ops) {
			t.Errorf("Expected no apply, got %v", f.ops)
		}
	})

	t.Run("ReconfiguresWhenNeitherLocationHoldsState", func(t *testing.T) {
		// Given a stale pointer and no state at either location
		f, bp := setupTierFixture(t)

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up reconfigures and copies nothing
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !slices.Contains(f.ops, "reconfigure:backend") || slices.Contains(f.ops, "migrate-location:backend") {
			t.Errorf("Expected a reconfigure and no move, got %v", f.ops)
		}
	})

	t.Run("RefusesANewerConfiguredStateWithTheSameLineage", func(t *testing.T) {
		// Given a stale pointer, an empty configured state, and an old state with the same lineage and a lower serial
		f, bp := setupTierFixture(t)
		f.configured = &terraforminfra.StateSnapshot{Lineage: "backend", Serial: 9}
		f.old = snapshot("backend")

		// When Up runs
		_, err := f.prov.Up(context.Background(), bp)

		// Then Up refuses, moves nothing, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "same as or newer") {
			t.Fatalf("Expected a refusal, got %v", err)
		}
		if slices.Contains(f.ops, "migrate-location:backend") || firstApply(f.ops) != len(f.ops) {
			t.Errorf("Expected no move and no apply, got %v", f.ops)
		}
	})

	t.Run("ChangesNothingForAMatchingPointer", func(t *testing.T) {
		// Given a pointer that names the configured location
		f, bp := setupTierFixture(t)
		f.stale = false

		// When Up runs
		if _, err := f.prov.Up(context.Background(), bp); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then Up reads no location
		if slices.Contains(f.ops, "read-configured:backend") {
			t.Errorf("Expected no state read, got %v", f.ops)
		}
	})
}

func TestProvisioner_Apply_BackendTierBeforeCluster(t *testing.T) {
	applyWithBackend := func(t *testing.T, f *moveFixture, id string) string {
		t.Helper()
		var seen string
		f.stack.ApplyFunc = func(_ *blueprintv1alpha1.Blueprint, applied string) error {
			if applied == id {
				seen = f.backend
			}
			return nil
		}
		bp := componentsBlueprint("workstation", "cluster", "backend", "gitops")
		bp.Backend = "backend"
		if err := f.prov.Apply(context.Background(), bp, id); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		return seen
	}

	t.Run("AppliesTheComponentWithLocalStateWhenThereIsNoKubeconfig", func(t *testing.T) {
		// Given a kubernetes backend, a tier component, and no kubeconfig
		f := setupMoveFixture(t, "kubernetes")
		if err := os.Remove(filepath.Join(f.mocks.Runtime.ConfigRoot, ".kube", "config")); err != nil {
			t.Fatalf("Failed to remove the kubeconfig: %v", err)
		}

		// When Apply is called for the component
		seen := applyWithBackend(t, f, "workstation")

		// Then the apply ran on the local backend and the configured backend is restored
		if seen != "local" {
			t.Errorf("Expected the apply on the local backend, got %q", seen)
		}
		if f.backend != "kubernetes" {
			t.Errorf("Expected the backend restored to kubernetes, got %q", f.backend)
		}
	})

	t.Run("DoesNotReadTheClusterForAStrandedLocalState", func(t *testing.T) {
		// Given no kubeconfig, a kubernetes pointer, and the state in the local file
		f := setupMoveFixture(t, "kubernetes")
		if err := os.Remove(filepath.Join(f.mocks.Runtime.ConfigRoot, ".kube", "config")); err != nil {
			t.Fatalf("Failed to remove the kubeconfig: %v", err)
		}
		f.pointers["backend"], f.local["backend"] = "kubernetes", snapshot("a")
		f.stack.StateSnapshotFunc = func(*blueprintv1alpha1.Blueprint, string) (*terraforminfra.StateSnapshot, error) {
			return nil, fmt.Errorf("no cluster")
		}

		// When Apply is called for the backend component
		// Then it applies with the local state
		if seen := applyWithBackend(t, f, "backend"); seen != "local" {
			t.Errorf("Expected the apply on the local backend, got %q", seen)
		}
	})

	t.Run("AppliesTheComponentThroughTheBackendPivotWhenAKubeconfigExists", func(t *testing.T) {
		// Given a kubernetes backend, a kubeconfig, and a tier component with state in the cluster
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["workstation"], f.remote["workstation"] = "kubernetes", snapshot("workstation")
		f.stack.UpFunc = func(bp *blueprintv1alpha1.Blueprint, _ ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			var ids []string
			for _, c := range bp.TerraformComponents {
				ids = append(ids, c.GetID())
			}
			f.ops = append(f.ops, fmt.Sprintf("up:%s@%s", strings.Join(ids, ","), f.backend))
			f.local["workstation"] = snapshot("applied")
			return false, nil
		}

		// When Apply is called for the component
		seen := applyWithBackend(t, f, "workstation")

		// Then the component applies with local state, and its state moves back to the cluster
		if seen != "" {
			t.Errorf("Expected no direct apply, got one on %q", seen)
		}
		want := []string{"migrate:workstation@local", "up:workstation@local", "migrate:workstation@kubernetes", "remove:workstation"}
		if !slices.Equal(f.ops, want) {
			t.Errorf("Expected %v, got %v", want, f.ops)
		}
		if f.remote["workstation"] == nil || f.remote["workstation"].Lineage != "applied" {
			t.Errorf("Expected the applied state in the cluster, got %+v", f.remote["workstation"])
		}
		if f.backend != "kubernetes" {
			t.Errorf("Expected the backend restored to kubernetes, got %q", f.backend)
		}
	})

	t.Run("ReturnsAnErrorWhenAHookStopsThePivot", func(t *testing.T) {
		// Given a kubernetes backend, a kubeconfig, and a hook that stops the apply
		f := setupMoveFixture(t, "kubernetes")
		f.pointers["workstation"], f.remote["workstation"] = "kubernetes", snapshot("workstation")
		f.stack.UpFunc = func(*blueprintv1alpha1.Blueprint, ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return true, nil
		}
		bp := componentsBlueprint("workstation", "cluster", "backend", "gitops")
		bp.Backend = "backend"

		// When Apply is called for the component
		err := f.prov.Apply(context.Background(), bp, "workstation")

		// Then Apply returns an error and does not move the state back to the cluster
		if err == nil || !strings.Contains(err.Error(), "a hook stopped the apply of workstation") {
			t.Fatalf("Expected a stopped apply error, got %v", err)
		}
		if slices.Contains(f.ops, "migrate:workstation@kubernetes") {
			t.Errorf("Expected no move back to the cluster, got %v", f.ops)
		}
	})

	t.Run("AppliesTheComponentDirectlyOnAnotherBackendType", func(t *testing.T) {
		// Given an s3 backend, a kubeconfig, and a tier component with remote state
		f := setupMoveFixture(t, "s3")
		f.pointers["workstation"], f.remote["workstation"] = "s3", snapshot("workstation")

		// When Apply is called for the component
		seen := applyWithBackend(t, f, "workstation")

		// Then the apply runs on the s3 backend and moves no state
		if seen != "s3" {
			t.Errorf("Expected the apply on the s3 backend, got %q", seen)
		}
		if len(f.ops) != 0 {
			t.Errorf("Expected no state moves, got %v", f.ops)
		}
	})

	t.Run("AppliesAComponentOutsideTheTierOnKubernetesWithNoKubeconfig", func(t *testing.T) {
		// Given a kubernetes backend, no kubeconfig, and a component after the backend component
		f := setupMoveFixture(t, "kubernetes")
		if err := os.Remove(filepath.Join(f.mocks.Runtime.ConfigRoot, ".kube", "config")); err != nil {
			t.Fatalf("Failed to remove the kubeconfig: %v", err)
		}

		// When Apply is called for it
		seen := applyWithBackend(t, f, "gitops")

		// Then the apply keeps the kubernetes backend
		if seen != "kubernetes" {
			t.Errorf("Expected the apply on the kubernetes backend, got %q", seen)
		}
	})
}

func TestProvisioner_Apply_BackendTierLocationChange(t *testing.T) {
	t.Run("ReconfiguresTheBackendComponentBeforeTheApply", func(t *testing.T) {
		// Given a stale pointer and state at the configured location
		f, bp := setupTierFixture(t)
		f.configured = snapshot("backend")
		f.stack.ApplyFunc = func(_ *blueprintv1alpha1.Blueprint, id string) error {
			f.ops = append(f.ops, "apply:"+id)
			return nil
		}

		// When Apply is called for the backend component
		if err := f.prov.Apply(context.Background(), bp, "backend"); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then Apply reconfigures and then applies through the backend pivot
		want := []string{"read-configured:backend", "read-pointer:backend@system-terraform/backend", "reconfigure:backend", "migrate:backend@local", "up:backend@local", "migrate:backend@kubernetes", "remove:backend"}
		if !slices.Equal(f.ops, want) {
			t.Errorf("Expected %v, got %v", want, f.ops)
		}
	})

	t.Run("DoesNotCheckAComponentOutsideTheBackendTier", func(t *testing.T) {
		// Given a stale pointer for the backend component
		f, bp := setupTierFixture(t)
		f.stack.ApplyFunc = func(_ *blueprintv1alpha1.Blueprint, id string) error {
			f.ops = append(f.ops, "apply:"+id)
			return nil
		}

		// When Apply is called for a component outside the tier
		if err := f.prov.Apply(context.Background(), bp, "hello"); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then Apply reads no location
		if !slices.Equal(f.ops, []string{"apply:hello"}) {
			t.Errorf("Expected only the apply, got %v", f.ops)
		}
	})
}

func TestProvisioner_Up_KubernetesNamespaceChangeContinue(t *testing.T) {
	t.Run("MovesNothingWhenTheContinuedRunSkipsTheBackendTier", func(t *testing.T) {
		// Given a stopped run that finished the tier and gitops, then a changed namespace for gitops
		f, bp := setupNamespaceFixture(t)
		f.mocks.Runtime.WindsorScratchPath = t.TempDir()
		drift := false
		f.stack.KubernetesNamespaceChangeFunc = func(id string) (string, bool, error) {
			return "system-terraform", drift && id == "gitops", nil
		}
		f.stack.HasRemoteStateFunc = func(*blueprintv1alpha1.Blueprint, string) (bool, error) { return true, nil }
		plan, err := f.prov.PlanRun(bp, "up", "gitops", false)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if _, err := f.prov.Up(context.Background(), bp); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if err := f.prov.RecordPartialRun(bp, plan); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		drift = true
		f.ops = nil

		// When the run continues with hello only
		if _, err := f.prov.PlanRun(bp, "up", "", true); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if _, err := f.prov.Up(context.Background(), bp); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then Up leaves the state of gitops in the kubernetes backend
		if slices.Contains(f.ops, "migrate:gitops@local") || f.pointers["gitops"] != "kubernetes" {
			t.Errorf("Expected no move of gitops to local, got %v", f.ops)
		}
	})
}

func TestProvisioner_Apply_KubernetesNamespaceChange(t *testing.T) {
	t.Run("RefusesABackendTierComponent", func(t *testing.T) {
		// Given a changed namespace for components outside the backend tier
		f, bp := setupNamespaceFixture(t)
		applied := false
		f.stack.ApplyFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			applied = true
			return nil
		}

		// When Apply is called for the backend component
		err := f.prov.Apply(context.Background(), bp, "backend")

		// Then Apply refuses, names the old namespace, and applies nothing
		if err == nil || !strings.Contains(err.Error(), "namespace system-terraform") {
			t.Fatalf("Expected a namespace move error, got %v", err)
		}
		if applied {
			t.Error("Expected no terraform apply")
		}
	})

	t.Run("AppliesAComponentOutsideTheBackendTier", func(t *testing.T) {
		// Given a changed namespace
		f, bp := setupNamespaceFixture(t)
		applied := false
		f.stack.ApplyFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			applied = true
			return nil
		}

		// When Apply is called for a component outside the tier
		err := f.prov.Apply(context.Background(), bp, "hello")

		// Then Apply runs terraform apply
		if err != nil || !applied {
			t.Fatalf("Expected the apply to run, got applied=%v err=%v", applied, err)
		}
	})
}
