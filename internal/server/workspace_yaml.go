package server

import (
	"bytes"
	"easylab/internal/devcontainer"
	"easylab/internal/providers/workspace"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// workspaceTemplatesYAMLSkeleton seeds the YAML editor when there is nothing to
// seed it from: every supported key, commented out, as inline schema docs.
const workspaceTemplatesYAMLSkeleton = `# Workspace templates for this lab. Each entry is a workspace flavor students
# can pick on their dashboard. Only "name" is required — uncomment what you need.
workspace_templates:
  - name: default
    # draft: true                                # hidden from students; try it from the lab
    #                                             # page, then publish it when it works
    # ide: code-server                           # or openchamber, for AI/agent labs:
    #                                             # an OpenChamber + OpenCode workspace.
    #                                             # openchamber requires image, and rejects
    #                                             # extensions, vscode_settings, git_folder
    #                                             # and devcontainer. Its workspaces are
    #                                             # never auto-paused (no activity signal).
    # image: codercom/code-server:latest         # overrides the IDE's default image
    # home_dir: /home/openchamber                # openchamber only: the home inside your own
    #                                             # image. The volume is mounted here and the
    #                                             # repo is cloned to <home_dir>/project, so it
    #                                             # must match the image (upstream's Dockerfile
    #                                             # gives /home/openchamber, a node base keeps
    #                                             # /home/node). Wrong, and the agent's chats
    #                                             # live outside the volume and are lost on
    #                                             # every restart.
    # git_repo: https://gitlab.com/user/repo.git # cloned into the workspace on first start
    # git_branch: main
    # git_folder: exercises                      # subfolder opened in the IDE
    # git_shallow: true                          # clone only the latest commit: faster, but no history
    # git_auth_secret: gitcred                   # basic-auth Secret for a private git_repo (http(s) only)
    # image_pull_secrets:                        # dockerconfigjson Secrets the kubelet pulls images with
    #   - regcred
    # cpu: 500m                                  # request; also the limit when cpu_limit is unset
    # memory: 1Gi                                # request; also the limit when memory_limit is unset
    # cpu_limit: "1"                             # optional — overrides the limit independently of cpu
    # memory_limit: 2Gi                          # optional — overrides the limit independently of memory
    # disk_size: 5Gi                             # volume size; defaults to 5Gi
    # ephemeral: false                           # true drops the volume — student work is
    #                                             # then lost whenever the pod is rescheduled
    # storage_class: csi-cinder-high-speed       # overrides the cluster default; set it on a
    #                                             # BYO cluster whose default is node-local
    # startup_script: |                          # runs (best-effort) before the IDE starts
    #   apt-get update && apt-get install -y jq
    # dotfiles_repo: https://github.com/you/dotfiles
    # extensions:                                # VS Code extension IDs or .vsix URLs
    #   - golang.go
    #   - ms-python.python
    # vscode_settings:                           # written to the IDE's user settings.json on
    #   editor.fontSize: 14                      # first start (kept if the student edits it)
    #   chat.disableAIFeatures: true
    # auto_run_tasks: true                       # run the repo's .vscode/tasks.json folder-open
    #                                             # tasks on start. Turns workspace trust off for
    #                                             # the whole IDE session, which is what VS Code
    #                                             # requires to run a task unasked. Reaches new
    #                                             # workspaces only; recreate an existing one
    # env:                                       # passed to the workspace container
    #   FOO: bar
    # node_selector:                             # pins workspace pods to nodes with these labels
    #   pool: workspaces
    # sidecars:                                  # extra containers, reachable at localhost:<port>
    #   - name: db
    #     image: postgres:16
    #     ports: [5432]
    #     env:
    #       POSTGRES_PASSWORD: postgres
    #     privileged: false                      # needed by docker-in-docker; escalates to the node
    #     capabilities: [SYS_ADMIN]
    # mounts:                                    # ConfigMaps/Secrets already in the workspace namespace
    #   - type: configmap                        # configmap | secret
    #     name: my-config
    #     path: /etc/config
    # devcontainer:                              # build the image from a devcontainer.json
    #   enabled: true                            # requires git_repo; conflicts with image
    #   dir: .devcontainer                       # folder holding devcontainer.json
    #   cache_repo: registry.example.com/cache   # REQUIRED unless use_in_cluster_cache is set —
    #                                             # without one every student rebuilds from scratch
    #   use_in_cluster_cache: false               # provision the build cache in-cluster instead
    #   registry_auth_secret: regcred            # existing dockerconfigjson Secret in the namespace
    #   fallback_image: codercom/code-server:latest
    #   insecure: false                          # bypass registry/git TLS verification
    #   config_repo: https://gitlab.com/org/devcontainer-config.git # devcontainer.json lives here
    #                                             # instead of git_repo; dir is then relative to it
    #   config_branch: main
    #   config_auth_secret: gitcred              # basic-auth Secret for a private config_repo
    # slides:                                    # build a SliDesk deck and serve it in the lab
    #   repo: https://gitlab.com/org/talk.git    # REQUIRED — the repo holding the deck
    #   branch: main
    #   folder: talks/intro                      # dir holding main.sdf / main.md; repo root if unset
    #   auth_secret: gitcred                     # basic-auth Secret for a private repo;
    #                                             # falls back to git_auth_secret
    #                                             # the built deck is served at
    #                                             # slides-<template>.<lab domain> and becomes the
    #                                             # template's slides link unless resource_link is set
`

// workspaceTemplatesDoc is the YAML document admins edit. It carries no yaml
// tags on purpose: parsing and marshalling bridge through JSON so the existing
// json tags on WorkspaceTemplate are the single source of truth for the schema.
// A field added to WorkspaceTemplate is therefore editable in YAML immediately,
// under the same key it already has in the persisted job file.
type workspaceTemplatesDoc struct {
	WorkspaceTemplates []WorkspaceTemplate `json:"workspace_templates"`
}

// parseWorkspaceTemplatesYAML decodes the workspace templates document typed
// into the admin YAML editor. Unknown keys are rejected rather than ignored: a
// typo like "imagee" must fail in the editor, not silently ship a lab whose
// workspaces are missing their image.
func parseWorkspaceTemplatesYAML(s string) ([]WorkspaceTemplate, error) {
	if strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("the YAML is empty: define at least one workspace template")
	}

	var raw interface{}
	if err := yaml.Unmarshal([]byte(s), &raw); err != nil {
		return nil, fmt.Errorf("invalid YAML: %s", cleanYAMLError(err))
	}

	// Accept a bare list of templates as well as a full workspace_templates: mapping,
	// so pasting just the list works.
	if list, ok := raw.([]interface{}); ok {
		raw = map[string]interface{}{"workspace_templates": list}
	}

	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("unsupported YAML structure: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	var doc workspaceTemplatesDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, errors.New(cleanDecodeError(err))
	}

	if err := validateWorkspaceTemplates(doc.WorkspaceTemplates); err != nil {
		return nil, err
	}
	normalizeIDE(doc.WorkspaceTemplates)
	return doc.WorkspaceTemplates, nil
}

// normalizeIDE rewrites the retired "openvscode" value to code-server in place,
// so a lab saved before OpenVSCode support was removed round-trips through the
// editor as code-server instead of carrying a value nothing honours any more.
func normalizeIDE(templates []WorkspaceTemplate) {
	for i := range templates {
		if templates[i].IDE == workspace.IDEOpenVSCode {
			templates[i].IDE = workspace.IDECodeServer
		}
	}
}

// marshalWorkspaceTemplatesYAML renders templates back to the editor's document
// shape, for seeding from the wizard and for exporting an existing lab.
func marshalWorkspaceTemplatesYAML(templates []WorkspaceTemplate) (string, error) {
	encoded, err := json.Marshal(workspaceTemplatesDoc{WorkspaceTemplates: exportableTemplates(templates)})
	if err != nil {
		return "", fmt.Errorf("failed to encode workspace templates: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.UseNumber()
	node, err := jsonToYAMLNode(dec)
	if err != nil {
		return "", fmt.Errorf("failed to encode workspace templates: %w", err)
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return "", fmt.Errorf("failed to render YAML: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("failed to render YAML: %w", err)
	}
	return buf.String(), nil
}

// exportableTemplates strips the fields EasyLab fills in itself, so the document
// an admin is handed is one they can edit and paste straight back. Today that is
// just slides.url: parseWorkspaceTemplatesYAML rejects it, following this file's
// rule that dead config is refused rather than ignored — which would make an
// unedited export of a lab with a built deck fail to re-import.
func exportableTemplates(templates []WorkspaceTemplate) []WorkspaceTemplate {
	// nil in, nil out: an empty slice would marshal as "[]" where the existing
	// export emits "null", which is a visible change to a document admins read.
	if templates == nil {
		return nil
	}
	// Slides is deep-copied because it is a pointer into the live LabConfig, so
	// clearing the field in place would wipe the lab's own record of where its deck
	// is served. Clearing a second field here would need its own copy first.
	out := make([]WorkspaceTemplate, len(templates))
	copy(out, templates)
	for i := range out {
		if out[i].Slides == nil {
			continue
		}
		slides := *out[i].Slides
		slides.URL = ""
		out[i].Slides = &slides
	}
	return out
}

// jsonToYAMLNode converts JSON into a YAML node tree, keeping the key order
// json.Marshal emitted — which is struct field order, so "name" leads every
// template. Handing yaml.v3 a decoded map instead would sort keys alphabetically
// and bury the name in the middle of each entry.
func jsonToYAMLNode(dec *json.Decoder) (*yaml.Node, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}

	delim, ok := token.(json.Delim)
	if !ok {
		return yamlScalarNode(token)
	}

	switch delim {
	case '{':
		node := &yaml.Node{Kind: yaml.MappingNode}
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, err := yamlScalarNode(keyToken)
			if err != nil {
				return nil, err
			}
			value, err := jsonToYAMLNode(dec)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, key, value)
		}
		_, err := dec.Token() // closing brace
		return node, err
	case '[':
		node := &yaml.Node{Kind: yaml.SequenceNode}
		for dec.More() {
			value, err := jsonToYAMLNode(dec)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, value)
		}
		_, err := dec.Token() // closing bracket
		return node, err
	}
	return nil, fmt.Errorf("unexpected JSON delimiter %q", delim)
}

// yamlScalarNode leaves scalar rendering to yaml.v3, so strings that look like
// numbers stay quoted ("2") and multi-line scripts become literal blocks.
func yamlScalarNode(token json.Token) (*yaml.Node, error) {
	if token == nil {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}

	value := token
	// UseNumber keeps JSON numbers exact, but json.Number is a string underneath
	// and would render quoted.
	if num, ok := token.(json.Number); ok {
		if i, err := num.Int64(); err == nil {
			value = i
		} else {
			f, err := num.Float64()
			if err != nil {
				return nil, fmt.Errorf("invalid number %q: %w", num.String(), err)
			}
			value = f
		}
	}

	node := &yaml.Node{}
	if err := node.Encode(value); err != nil {
		return nil, fmt.Errorf("failed to encode %v: %w", value, err)
	}
	return node, nil
}

// validateWorkspaceTemplates rejects templates that would deploy into something
// broken or surprising. It deliberately catches cases the runtime would
// otherwise swallow — an unknown mount type silently becomes a ConfigMap, and a
// mount missing its name or path is dropped from the pod.
func validateWorkspaceTemplates(templates []WorkspaceTemplate) error {
	if len(templates) == 0 {
		return fmt.Errorf("no workspace templates defined: workspace_templates must list at least one template")
	}

	seen := make(map[string]bool, len(templates))
	for i, t := range templates {
		where := fmt.Sprintf("template %d", i+1)
		if strings.TrimSpace(t.Name) == "" {
			return fmt.Errorf("%s: name is required", where)
		}
		where = fmt.Sprintf("template %q", t.Name)

		if seen[t.Name] {
			return fmt.Errorf("duplicate template name %q: names must be unique within a lab", t.Name)
		}
		seen[t.Name] = true

		// IDEOpenVSCode is still accepted so labs saved before OpenVSCode support
		// was removed keep loading; normalizeIDE rewrites it to code-server.
		if t.IDE != "" && t.IDE != workspace.IDEOpenVSCode && t.IDE != workspace.IDECodeServer && t.IDE != workspace.IDEOpenChamber {
			return fmt.Errorf("%s: ide must be %q or %q, got %q", where, workspace.IDECodeServer, workspace.IDEOpenChamber, t.IDE)
		}
		if err := validateIDEFeatures(where, t); err != nil {
			return err
		}
		if t.GitRepo != "" && !validateURL(t.GitRepo) {
			return fmt.Errorf("%s: git_repo %q is not a valid URL", where, t.GitRepo)
		}
		if err := validateResourceLink(t.ResourceLink); err != nil {
			return fmt.Errorf("%s: resource_link must be a full http:// or https:// URL (for example https://example.com/slides), without a username or password", where)
		}
		if t.DotfilesRepo != "" && !validateURL(t.DotfilesRepo) {
			return fmt.Errorf("%s: dotfiles_repo %q is not a valid URL", where, t.DotfilesRepo)
		}
		if err := validatePersistence(where, t); err != nil {
			return err
		}
		if err := validateVSCodeSettings(where, t.VSCodeSettings); err != nil {
			return err
		}

		if err := validateSidecars(where, t.Sidecars); err != nil {
			return err
		}
		if err := validateMounts(where, t.Mounts); err != nil {
			return err
		}
		if err := validateAuthSecrets(where, t); err != nil {
			return err
		}
		if err := validateDevcontainer(where, t); err != nil {
			return err
		}
		if err := validateSlides(where, t); err != nil {
			return err
		}
	}
	return nil
}

// validateSlides checks a template's SliDesk block. The repo goes through
// validateURL, not validateServerFetchURL: the clone runs in an init container in
// the lab's own cluster, exactly like git_repo, so an ssh:// remote and a
// private-network git host are both legitimate here.
func validateSlides(where string, t WorkspaceTemplate) error {
	if t.Slides == nil {
		return nil
	}
	s := t.Slides

	if strings.TrimSpace(s.Repo) == "" {
		return fmt.Errorf("%s: slides.repo is required when a slides block is present — remove the block, or give the git repository holding the deck", where)
	}
	if !validateURL(s.Repo) {
		return fmt.Errorf("%s: slides.repo %q is not a valid URL", where, s.Repo)
	}
	// URL is where EasyLab publishes the built deck. Accepting one from the admin
	// would let the templates YAML claim a deck exists at an address EasyLab never
	// served — and the next reconcile would overwrite it anyway.
	if strings.TrimSpace(s.URL) != "" {
		return fmt.Errorf("%s: slides.url is filled in by EasyLab once the deck is built and cannot be set here — use resource_link to point at slides you host yourself", where)
	}
	if folder := strings.TrimSpace(s.Folder); folder != "" {
		if strings.HasPrefix(folder, "/") {
			return fmt.Errorf("%s: slides.folder %q must be relative to the repository root", where, s.Folder)
		}
		for _, part := range strings.Split(folder, "/") {
			if part == ".." {
				return fmt.Errorf("%s: slides.folder %q must stay inside the repository", where, s.Folder)
			}
		}
	}
	// Same rule as git_auth_secret: the credentials are basic auth, which only an
	// HTTP(S) remote sends. Over ssh the secret would be mounted, ignored, and the
	// clone would fail on the key instead — a confusing way to learn it did nothing.
	if strings.TrimSpace(s.AuthSecret) != "" {
		if u, err := url.Parse(strings.TrimSpace(s.Repo)); err == nil && u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("%s: slides.auth_secret needs an http(s) slides.repo — %q uses %q, which does not authenticate with a username and password", where, s.Repo, u.Scheme)
		}
	}
	return nil
}

// validateIDEFeatures rejects template keys the chosen IDE cannot honour.
//
// Each one is refused rather than ignored for the same reason the rest of this
// file refuses dead config: a lab author who lists VS Code extensions for an
// OpenChamber workspace has misunderstood what they are configuring, and a
// workshop is a bad place to find that out. Only openchamber has restrictions
// today; code-server honours everything, so it takes this function's zero path.
func validateIDEFeatures(where string, t WorkspaceTemplate) error {
	// home_dir exists because OpenChamber's image is the lab's, so its home is
	// too. For an IDE whose image EasyLab controls the home is already known, and
	// honouring an override there would mount the volume somewhere the IDE does
	// not keep its state.
	if home := strings.TrimSpace(t.HomeDir); home != "" {
		if t.IDE != workspace.IDEOpenChamber {
			return fmt.Errorf("%s: home_dir only applies to ide %q, whose image the lab supplies — %s runs a known image with a fixed home", where, workspace.IDEOpenChamber, workspace.IDECodeServer)
		}
		if err := validateHomeDir(where, home); err != nil {
			return err
		}
	}

	if t.IDE != workspace.IDEOpenChamber {
		return nil
	}
	// OpenChamber publishes no official image, so there is no sensible default to
	// fall back to (see kube.DefaultImageForIDE).
	if strings.TrimSpace(t.Image) == "" {
		return fmt.Errorf("%s: ide %q requires image — OpenChamber publishes no official image, so the lab must name the one to run", where, workspace.IDEOpenChamber)
	}
	if len(t.Extensions) > 0 {
		return fmt.Errorf("%s: extensions needs a VS Code-based ide — %q installs none", where, workspace.IDEOpenChamber)
	}
	if len(t.VSCodeSettings) > 0 {
		return fmt.Errorf("%s: vscode_settings needs a VS Code-based ide — %q reads none", where, workspace.IDEOpenChamber)
	}
	if t.AutoRunTasks {
		return fmt.Errorf("%s: auto_run_tasks needs a VS Code-based ide — %q has neither workspace trust nor tasks to run", where, workspace.IDEOpenChamber)
	}
	if t.Devcontainer != nil && t.Devcontainer.Enabled {
		return fmt.Errorf("%s: devcontainer needs an ide that ships a relocatable server bundle to inject into the built image — %q does not", where, workspace.IDEOpenChamber)
	}
	if strings.TrimSpace(t.GitFolder) != "" {
		return fmt.Errorf("%s: git_folder needs an ide that opens a folder on start — %q opens the project from its own UI", where, workspace.IDEOpenChamber)
	}
	// Both of these are per-workspace secrets EasyLab generates and owns.
	for key := range t.Env {
		switch strings.ToUpper(strings.TrimSpace(key)) {
		// The access secret is appended after the template's env (see
		// createDeployment), so a template setting it would be overwritten with the
		// password the student was actually given.
		case openChamberPasswordEnv:
			return fmt.Errorf("%s: env %s is set by EasyLab to the student's own workspace password — remove it", where, openChamberPasswordEnv)
		// This one a template's env *would* win, and every workspace built from the
		// template would sign its sessions with the same key — which is what keeps
		// one student's session from opening another's workspace.
		case openChamberSessionSecretEnv:
			return fmt.Errorf("%s: env %s signs each student's own session and EasyLab generates one per workspace — a shared value would let one student's session open another's workspace, so remove it", where, openChamberSessionSecretEnv)
		}
	}
	return nil
}

// validateHomeDir checks a home_dir is usable as a mount path. The workspace
// volume is mounted there and the repo is cloned into a child of it, so a
// relative or unclean path would be rejected by the kubelet — after the lab is
// saved and a student has asked for a workspace — rather than here.
func validateHomeDir(where, home string) error {
	if !strings.HasPrefix(home, "/") {
		return fmt.Errorf("%s: home_dir %q must be an absolute path: it is where the workspace volume is mounted inside the image", where, home)
	}
	cleaned := path.Clean(home)
	if cleaned != home {
		return fmt.Errorf("%s: home_dir %q must be a plain absolute path, with no trailing slash and no . or .. segments (did you mean %q?)", where, home, cleaned)
	}
	if cleaned == "/" {
		return fmt.Errorf("%s: home_dir cannot be /: mounting the workspace volume over the root filesystem would hide everything the image ships", where)
	}
	return nil
}

// openChamberPasswordEnv is the variable OpenChamber reads its UI password from.
// EasyLab owns it (see openChamberProfile.authEnv in the kube backend), so a
// template may not set it.
const openChamberPasswordEnv = "OPENCHAMBER_UI_PASSWORD"

// openChamberSessionSecretEnv is the variable OpenChamber signs its browser
// sessions with. EasyLab generates one per workspace (see openChamberEnv in the
// kube backend) and mints the student's session with it, so a template may not
// set it: one value across a template's workspaces would make their sessions
// interchangeable.
const openChamberSessionSecretEnv = "OPENCODE_JWT_SECRET"

// validateVSCodeSettings checks the settings encode to valid JSON, since they
// are written verbatim as the IDE's settings.json — a file VS Code would
// otherwise reject at startup, silently dropping every setting in it.
func validateVSCodeSettings(where string, settings map[string]any) error {
	if len(settings) == 0 {
		return nil
	}
	for key := range settings {
		if strings.TrimSpace(key) == "" {
			return fmt.Errorf("%s: vscode_settings has an empty key", where)
		}
	}
	if _, err := json.Marshal(settings); err != nil {
		return fmt.Errorf("%s: vscode_settings is not valid JSON: %s", where, cleanDecodeError(err))
	}
	return nil
}

// validatePersistence rejects a template that both opts out of its volume and
// configures one. Silently ignoring the size (or the storage class) is exactly
// how a lab ends up losing student work without anyone noticing.
func validatePersistence(where string, t WorkspaceTemplate) error {
	if !t.Ephemeral {
		return nil
	}
	if strings.TrimSpace(t.DiskSize) != "" {
		return fmt.Errorf("%s: ephemeral conflicts with disk_size — an ephemeral workspace has no volume to size", where)
	}
	if strings.TrimSpace(t.StorageClass) != "" {
		return fmt.Errorf("%s: ephemeral conflicts with storage_class — an ephemeral workspace has no volume to place", where)
	}
	return nil
}

// validateAuthSecrets rejects credential references that would be silently
// ignored at the student's pod rather than fail visibly here.
func validateAuthSecrets(where string, t WorkspaceTemplate) error {
	for i, name := range t.ImagePullSecrets {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%s: image_pull_secrets %d: name must not be empty", where, i+1)
		}
	}

	secret := strings.TrimSpace(t.GitAuthSecret)
	if secret == "" {
		return nil
	}
	if strings.TrimSpace(t.GitRepo) == "" {
		return fmt.Errorf("%s: git_auth_secret requires git_repo — there is nothing to authenticate to without a repository", where)
	}
	// The credentials are basic auth, which only an HTTP(S) remote sends. Over ssh
	// the secret would be mounted, ignored, and the clone would fail on the key
	// instead — a confusing way to learn the field did nothing.
	if u, err := url.Parse(strings.TrimSpace(t.GitRepo)); err == nil && u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s: git_auth_secret needs an http(s) git_repo — %q uses %q, which does not authenticate with a username and password", where, t.GitRepo, u.Scheme)
	}
	return nil
}

// gitCredentialWarnings flags a token embedded in a repo URL. It warns rather
// than rejects: an inline credential works, and refusing it would break labs that
// already rely on it. What it costs is confidentiality — the URL is persisted to
// the job file, served by the jobs API and included in the templates export — so
// the admin is told, and decides.
func gitCredentialWarnings(templates []WorkspaceTemplate) []devcontainer.Warning {
	var out []devcontainer.Warning
	for _, t := range templates {
		where := strings.TrimSpace(t.Name)
		if where == "" {
			where = "template"
		}

		configRepo := ""
		if t.Devcontainer != nil {
			configRepo = t.Devcontainer.ConfigRepo
		}
		slidesRepo := ""
		if t.Slides != nil {
			slidesRepo = t.Slides.Repo
		}
		urls := map[string]string{"git_repo": t.GitRepo, "dotfiles_repo": t.DotfilesRepo, "devcontainer.config_repo": configRepo, "slides.repo": slidesRepo}
		for key, raw := range urls {
			if !urlEmbedsCredential(raw) {
				continue
			}
			authField := "git_auth_secret"
			switch key {
			case "devcontainer.config_repo":
				authField = "devcontainer.config_auth_secret"
			case "slides.repo":
				authField = "slides.auth_secret"
			}
			out = append(out, devcontainer.Warning{
				Key: key,
				Message: fmt.Sprintf("%s: %s embeds a credential in the URL. It is stored in the lab's job file, returned by the jobs API and included in the templates export. Use %s instead.",
					where, key, authField),
			})
			// A token in the URL is what git uses, so the secret is dead config the
			// admin will otherwise believe is in force.
			switch key {
			case "git_repo":
				if strings.TrimSpace(t.GitAuthSecret) != "" {
					out = append(out, devcontainer.Warning{
						Key:     "git_auth_secret",
						Message: fmt.Sprintf("%s: git_auth_secret is ignored — the git_repo URL carries its own credential, which git uses in preference.", where),
					})
				}
			case "devcontainer.config_repo":
				if t.Devcontainer != nil && strings.TrimSpace(t.Devcontainer.ConfigAuthSecret) != "" {
					out = append(out, devcontainer.Warning{
						Key:     "devcontainer.config_auth_secret",
						Message: fmt.Sprintf("%s: devcontainer.config_auth_secret is ignored — the config_repo URL carries its own credential, which git uses in preference.", where),
					})
				}
			case "slides.repo":
				if t.Slides != nil && strings.TrimSpace(t.Slides.AuthSecret) != "" {
					out = append(out, devcontainer.Warning{
						Key:     "slides.auth_secret",
						Message: fmt.Sprintf("%s: slides.auth_secret is ignored — the slides.repo URL carries its own credential, which git uses in preference.", where),
					})
				}
			}
		}
	}
	return out
}

// providerKeyWarnings flags what looks like an AI provider key set directly in a
// template's env. Like gitCredentialWarnings it warns rather than rejects: it
// works, and an admin may well accept the exposure for a one-afternoon lab. What
// it costs is confidentiality — env values are persisted to the lab's job file,
// returned by the jobs API and included in the templates export — so the admin
// is told, and decides. The alternative is a Secret under mounts: plus a
// startup_script that exports it, which keeps the key in the cluster.
func providerKeyWarnings(templates []WorkspaceTemplate) []devcontainer.Warning {
	var out []devcontainer.Warning
	for _, t := range templates {
		where := strings.TrimSpace(t.Name)
		if where == "" {
			where = "template"
		}
		for _, key := range sortedKeys(t.Env) {
			if !looksLikeCredentialEnv(key) {
				continue
			}
			out = append(out, devcontainer.Warning{
				Key: "env",
				Message: fmt.Sprintf("%s: env %s looks like a credential. It is stored in the lab's job file, returned by the jobs API and included in the templates export. Mount it from a Secret and export it in startup_script instead.",
					where, key),
			})
		}
	}
	return out
}

// looksLikeCredentialEnv reports whether an environment variable name is one
// secrets are conventionally passed in. It is a heuristic feeding a warning, not
// a gate, so a false positive costs the admin one sentence.
func looksLikeCredentialEnv(key string) bool {
	k := strings.ToUpper(strings.TrimSpace(key))
	for _, suffix := range []string{"_API_KEY", "_TOKEN", "_SECRET", "_PASSWORD", "APIKEY"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return k == "API_KEY" || k == "TOKEN"
}

// sortedKeys returns a map's keys in a stable order, so warnings come out the
// same way every time rather than in Go's randomized map order.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// urlEmbedsCredential reports whether a git URL carries a secret in its userinfo.
// A bare username is not one: "ssh://git@host/repo.git" is the ordinary way to
// write an ssh remote, and warning about it would teach admins to ignore the
// warning that matters.
func urlEmbedsCredential(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User == nil {
		return false
	}
	_, hasPassword := u.User.Password()
	return hasPassword
}

// validateDevcontainer rejects devcontainer templates that would fail at the
// student's pod rather than in the editor. Each rule here is a failure that
// otherwise only shows up minutes into a workshop.
func validateDevcontainer(where string, t WorkspaceTemplate) error {
	dc := t.Devcontainer
	if dc == nil || !dc.Enabled {
		return nil
	}
	if strings.TrimSpace(t.GitRepo) == "" {
		return fmt.Errorf("%s: devcontainer.enabled requires git_repo — it is always cloned into the workspace, and is where devcontainer.json is read from unless devcontainer.config_repo is set", where)
	}
	if strings.TrimSpace(t.Image) != "" {
		return fmt.Errorf("%s: devcontainer.enabled conflicts with image — the workspace image is built from devcontainer.json, so image would be ignored", where)
	}
	if strings.TrimSpace(dc.CacheRepo) == "" && !dc.UseInClusterCache {
		return fmt.Errorf("%s: devcontainer.cache_repo is required unless devcontainer.use_in_cluster_cache is set — without a layer cache registry every student rebuilds the devcontainer from scratch on first start", where)
	}

	configRepo := strings.TrimSpace(dc.ConfigRepo)
	if configRepo != "" && !validateURL(configRepo) {
		return fmt.Errorf("%s: devcontainer.config_repo %q is not a valid URL", where, configRepo)
	}
	if configAuth := strings.TrimSpace(dc.ConfigAuthSecret); configAuth != "" {
		if configRepo == "" {
			return fmt.Errorf("%s: devcontainer.config_auth_secret requires devcontainer.config_repo — there is nothing to authenticate to without a repository", where)
		}
		// Same reasoning as git_auth_secret: the credentials are basic auth, which
		// only an HTTP(S) remote sends.
		if u, err := url.Parse(configRepo); err == nil && u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("%s: devcontainer.config_auth_secret needs an http(s) devcontainer.config_repo — %q uses %q, which does not authenticate with a username and password", where, configRepo, u.Scheme)
		}
	}
	return nil
}

func validateSidecars(where string, sidecars []WorkspaceSidecar) error {
	for i, sc := range sidecars {
		if strings.TrimSpace(sc.Name) == "" {
			return fmt.Errorf("%s: sidecar %d: name is required", where, i+1)
		}
		if strings.TrimSpace(sc.Image) == "" {
			return fmt.Errorf("%s: sidecar %q: image is required", where, sc.Name)
		}
		for _, p := range sc.Ports {
			if p < 1 || p > 65535 {
				return fmt.Errorf("%s: sidecar %q: port %d is out of range (1-65535)", where, sc.Name, p)
			}
		}
	}
	return nil
}

func validateMounts(where string, mounts []WorkspaceMount) error {
	for i, m := range mounts {
		if strings.TrimSpace(m.Name) == "" {
			return fmt.Errorf("%s: mount %d: name is required", where, i+1)
		}
		if strings.TrimSpace(m.Path) == "" {
			return fmt.Errorf("%s: mount %q: path is required", where, m.Name)
		}
		// Empty means configmap, matching the workspace backend's default.
		switch strings.ToLower(strings.TrimSpace(m.Type)) {
		case "", "configmap", "secret":
		default:
			return fmt.Errorf("%s: mount %q: type must be \"configmap\" or \"secret\", got %q", where, m.Name, m.Type)
		}
	}
	return nil
}

// workspaceTemplatesFromRequest resolves a lab's workspace templates from
// whichever editor the admin was using. The YAML editor wins whenever it is the
// active mode: the wizard's inputs are only hidden, not removed, so preferring
// them here would silently deploy something other than what the admin sees.
func workspaceTemplatesFromRequest(r *http.Request) ([]WorkspaceTemplate, error) {
	if getFormValue(r, "templates_mode") == "yaml" {
		return parseWorkspaceTemplatesYAML(getFormValue(r, "templates_yaml"))
	}

	templates := parseWorkspaceTemplatesFromForm(r)
	// An empty form is not an error: a lab with no template at all falls back to
	// a default code-server workspace. Anything the admin did fill in, though,
	// goes through exactly the checks the YAML editor applies — duplicate names,
	// an OpenChamber template with no image, ephemeral combined with a disk size.
	// Form mode skipped all of them until now, so those labs were accepted here
	// and broke later, when a student asked for a workspace.
	if len(templates) == 0 {
		return nil, nil
	}
	if err := validateWorkspaceTemplates(templates); err != nil {
		return nil, err
	}
	normalizeIDE(templates)
	return templates, nil
}

// filenameSafe strips anything that could break out of a Content-Disposition header.
var filenameSafe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// ServeWorkspaceTemplatesYAML backs the admin YAML editor.
//
//	GET  ?lab_id=<id>[&download=1]  exports an existing lab's templates, for cloning
//	POST (wizard form fields)       seeds the editor from what the wizard currently holds
func (h *Handler) ServeWorkspaceTemplatesYAML(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.exportWorkspaceTemplatesYAML(w, r)
	case http.MethodPost:
		h.seedWorkspaceTemplatesYAML(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// exportWorkspaceTemplatesYAML renders an existing lab's workspace templates.
// Only the templates are exported — a lab's credentials never leave the server
// through this route.
func (h *Handler) exportWorkspaceTemplatesYAML(w http.ResponseWriter, r *http.Request) {
	labID := r.URL.Query().Get("lab_id")
	if labID == "" {
		http.Error(w, "lab_id is required", http.StatusBadRequest)
		return
	}

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	var templates []WorkspaceTemplate
	stackName := ""
	if job.Config != nil {
		templates = job.Config.GetWorkspaceTemplates()
		stackName = job.Config.StackName
	}
	job.mu.RUnlock()

	rendered, err := marshalWorkspaceTemplatesYAML(templates)
	if err != nil {
		log.Printf("Failed to render workspace templates YAML for lab %s: %v", labID, err)
		http.Error(w, "Failed to export workspace templates", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/x-yaml")
	if r.URL.Query().Get("download") == "1" {
		name := filenameSafe.ReplaceAllString(stackName, "")
		if name == "" {
			name = filenameSafe.ReplaceAllString(labID, "")
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=workspace-templates-%s.yaml", name))
	}
	fmt.Fprint(w, rendered)
}

// seedWorkspaceTemplatesYAML turns the wizard's current fields into YAML, so
// switching to the editor never starts from a blank page. With nothing filled in
// yet the admin gets the commented skeleton instead.
func (h *Handler) seedWorkspaceTemplatesYAML(w http.ResponseWriter, r *http.Request) {
	if err := h.parseForm(w, r, 0); err != nil {
		log.Printf("Failed to parse form while seeding templates YAML: %v", err)
		http.Error(w, "Failed to read the form", http.StatusBadRequest)
		return
	}

	templates := parseWorkspaceTemplatesFromForm(r)
	w.Header().Set("Content-Type", "application/x-yaml")
	if len(templates) == 0 {
		fmt.Fprint(w, workspaceTemplatesYAMLSkeleton)
		return
	}

	rendered, err := marshalWorkspaceTemplatesYAML(templates)
	if err != nil {
		log.Printf("Failed to render workspace templates YAML from form: %v", err)
		http.Error(w, "Failed to build YAML from the form", http.StatusInternalServerError)
		return
	}
	fmt.Fprint(w, rendered)
}

// ValidateWorkspaceTemplatesYAML checks the editor's contents without creating a
// lab, so admins can find their typos before a deployment does.
func (h *Handler) ValidateWorkspaceTemplatesYAML(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := h.parseForm(w, r, 0); err != nil {
		log.Printf("Failed to parse form while validating templates YAML: %v", err)
		writeToast(w, false, "Could not read the submitted YAML.")
		return
	}

	templates, err := parseWorkspaceTemplatesYAML(getFormValue(r, "templates_yaml"))
	if err != nil {
		// This error describes the admin's own YAML rather than server internals,
		// so surfacing it is the whole point of the endpoint.
		writeToast(w, false, template.HTMLEscapeString(err.Error()))
		return
	}

	names := make([]string, 0, len(templates))
	for _, t := range templates {
		names = append(names, t.Name)
	}
	msg := fmt.Sprintf("Valid — %d template(s): %s", len(templates), strings.Join(names, ", "))

	// Warnings ride the success toast: these are things that work but cost the
	// admin something they would not otherwise be told about.
	for _, warn := range gitCredentialWarnings(templates) {
		msg += " — " + warn.Message
	}
	for _, warn := range providerKeyWarnings(templates) {
		msg += " — " + warn.Message
	}
	writeToast(w, true, template.HTMLEscapeString(msg))
}

// cleanYAMLError flattens yaml.v3's multi-line errors into one line an admin can
// read in a toast.
func cleanYAMLError(err error) string {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	msg = strings.TrimPrefix(msg, "unmarshal errors:\n")
	fields := strings.Split(msg, "\n")
	for i, f := range fields {
		fields[i] = strings.TrimSpace(f)
	}
	return strings.Join(fields, "; ")
}

// cleanDecodeError rewords the JSON decoder's struct-oriented errors in terms of
// the YAML keys the admin actually typed.
func cleanDecodeError(err error) string {
	msg := strings.TrimPrefix(err.Error(), "json: ")
	for _, prefix := range []string{
		"Go struct field workspaceTemplatesDoc.",
		"Go struct field WorkspaceTemplate.",
		"Go struct field WorkspaceSidecar.",
		"Go struct field WorkspaceMount.",
	} {
		msg = strings.ReplaceAll(msg, prefix, "")
	}
	msg = strings.ReplaceAll(msg, "Go value of type server.workspaceTemplatesDoc", "a workspace_templates: list")
	return msg
}
