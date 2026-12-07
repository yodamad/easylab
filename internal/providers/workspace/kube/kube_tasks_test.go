package kube

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"easylab/internal/providers/workspace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEffectiveUserSettings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		settings map[string]any
		autoRun  bool
		want     map[string]any
	}{
		{
			name: "off with nothing set",
			want: nil,
		},
		{
			name:     "off leaves the template's own settings alone",
			settings: map[string]any{"editor.fontSize": 14},
			want:     map[string]any{"editor.fontSize": 14},
		},
		{
			name:    "on seeds the setting",
			autoRun: true,
			want:    map[string]any{autoRunTasksSettingKey: "on"},
		},
		{
			name:     "on keeps the template's own settings",
			settings: map[string]any{"editor.fontSize": 14},
			autoRun:  true,
			want:     map[string]any{"editor.fontSize": 14, autoRunTasksSettingKey: "on"},
		},
		{
			// A lab that wants the trust prompt gone but its tasks left alone says so
			// in vscode_settings, and must not have it overwritten.
			name:     "an explicit value wins",
			settings: map[string]any{autoRunTasksSettingKey: "off"},
			autoRun:  true,
			want:     map[string]any{autoRunTasksSettingKey: "off"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// The expected values are strings on purpose: task.allowAutomaticTasks is
			// an on/off enum, and VS Code ignores a boolean there — silently.
			got := effectiveUserSettings(workspace.Spec{VSCodeSettings: tt.settings, AutoRunTasks: tt.autoRun})
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestEffectiveUserSettings_LeavesTheTemplateMapAlone pins the one rule that is
// invisible from the returned value: specFromTemplate hands over the map stored
// on the job itself, so merging in place would persist the seeded key into the
// lab's job file and into its templates export.
func TestEffectiveUserSettings_LeavesTheTemplateMapAlone(t *testing.T) {
	t.Parallel()

	settings := map[string]any{"editor.fontSize": 14}
	got := effectiveUserSettings(workspace.Spec{VSCodeSettings: settings, AutoRunTasks: true})

	assert.Equal(t, map[string]any{"editor.fontSize": 14}, settings, "the template's map must come back untouched")
	assert.Equal(t, "on", got[autoRunTasksSettingKey])
}

func TestCodeServerStartArgs_AutoRunTasks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		autoRun  bool
		wantFlag bool
	}{
		{name: "off", autoRun: false, wantFlag: false},
		{name: "on", autoRun: true, wantFlag: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spec := workspace.Spec{LabID: "job-1", Owner: "frank", AutoRunTasks: tt.autoRun}
			args := codeServerStartArgs(spec, codeServerProfile)

			require.NotEmpty(t, args)
			// The folder is code-server's positional argument: a flag appended after
			// it would be read as a second folder to open.
			assert.Equal(t, openFolder(spec, codeServerProfile), args[len(args)-1], "the folder must stay last")
			if tt.wantFlag {
				// Contains compares whole elements, which is the point: the flag is a
				// bare switch and must not be concatenated with anything.
				assert.Contains(t, args, "--disable-workspace-trust")
			} else {
				assert.NotContains(t, args, "--disable-workspace-trust")
			}
		})
	}
}

// TestEnsureWorkspace_AutoRunTasks covers what the option does to the pod, both
// halves at once: the flag on the IDE start, and the seeded setting. It also
// pins the consequence of the setting being derived rather than template-supplied
// — a template with no vscode_settings of its own used to produce no setup at
// all and run on the plain path, and now wraps.
func TestEnsureWorkspace_AutoRunTasks(t *testing.T) {
	tests := []struct {
		name    string
		autoRun bool
	}{
		{name: "off stays on the plain path", autoRun: false},
		{name: "on wraps the start and seeds the setting", autoRun: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, cs := newTestBackend()
			ws, err := b.EnsureWorkspace(context.Background(), workspace.Spec{
				LabID: "job-1", Owner: "frank", Domain: "d", Token: "t",
				AutoRunTasks: tt.autoRun,
			})
			require.NoError(t, err)

			c := ideContainer(t, cs, ws.ID)
			if !tt.autoRun {
				assert.Empty(t, c.Command, "nothing to set up: the IDE runs under the image's entrypoint")
				assert.NotContains(t, c.Args, "--disable-workspace-trust")
				return
			}

			require.Len(t, c.Command, 3, "the seeded setting must wrap the IDE start")
			assert.Empty(t, c.Args, "a wrapped start carries its arguments in the command")
			script := c.Command[2]
			assert.Contains(t, script, "code-server/User")
			assert.Contains(t, script, `"task.allowAutomaticTasks": "on"`)
			assert.Contains(t, script, "exec code-server")
			assert.Contains(t, script, "--disable-workspace-trust")
		})
	}
}

// TestEnsureWorkspace_AutoRunTasksOnPrebuiltDevcontainer covers the start path
// with the most quoting in it: a baked devcontainer image, whose whole bootstrap
// is passed as a single su -c argument.
func TestEnsureWorkspace_AutoRunTasksOnPrebuiltDevcontainer(t *testing.T) {
	b, cs := newTestBackend()

	spec := prebuiltDevcontainerSpec()
	spec.Devcontainer.RemoteUser = "vscode"
	spec.AutoRunTasks = true
	ws, err := b.EnsureWorkspace(context.Background(), spec)
	require.NoError(t, err)

	c := ideContainer(t, cs, ws.ID)
	require.Len(t, c.Command, 3)
	script := c.Command[2]
	assert.Contains(t, script, "exec su -s /bin/bash 'vscode' -c ")
	assert.Contains(t, script, "task.allowAutomaticTasks")
	assert.Contains(t, script, "--disable-workspace-trust")

	if _, err := exec.LookPath("bash"); err == nil {
		out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

// TestUserSettingsStep_SeededTaskSettingRunsInShell writes the seeded settings
// with real bash, because the file code-server reads is what decides whether the
// option works: the value has to arrive as the JSON string "on", the only form
// VS Code honours.
func TestUserSettingsStep_SeededTaskSettingRunsInShell(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	line := userSettingsStep(effectiveUserSettings(workspace.Spec{
		VSCodeSettings: map[string]any{"editor.fontSize": 14},
		AutoRunTasks:   true,
	}))
	require.NotEmpty(t, line)

	home := t.TempDir()
	cmd := exec.Command("bash", "-c", line)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	content, err := os.ReadFile(filepath.Join(home, ".local/share/code-server/User/settings.json"))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(content, &got), string(content))
	assert.Equal(t, map[string]any{
		"editor.fontSize":          float64(14),
		"task.allowAutomaticTasks": "on",
	}, got)
}

// TestAutoRunTasks_IgnoredForOpenChamber is the backstop behind validation: a lab
// saved before auto_run_tasks was rejected for OpenChamber must not have a VS
// Code flag or setting applied to an IDE that understands neither.
func TestAutoRunTasks_IgnoredForOpenChamber(t *testing.T) {
	t.Parallel()

	spec := workspace.Spec{
		LabID: "job-1", Owner: "frank", IDE: workspace.IDEOpenChamber,
		Image: "ghcr.io/org/openchamber:latest", AutoRunTasks: true,
	}
	p := profileForSpec(spec)

	assert.NotContains(t, setupSteps(spec, p), autoRunTasksSettingKey, "OpenChamber reads no VS Code settings")
	assert.Nil(t, ideStartArgs(spec, p), "OpenChamber starts from its environment, with no flags")
}
