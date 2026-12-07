---
icon: lucide/rocket
title: Create a Lab
---
# Creating a Lab

This page walks through the lab creation wizard: choosing infrastructure, defining
workspace templates, configuring HTTPS/DNS, and setting cleaning policies. See
[Managing Labs](admin-lab-management.md) for retrying, recreating, and everything
else you can do once a lab exists.

## Create a new lab

![Steps](screens/steps.png)

!!! warning "A locked credential storage is flagged up front"
    If [credential storage](admin.md#credential-storage) is locked when you open the
    wizard — a passphrase-protected store that nobody has unlocked since the last
    restart — a warning at the top of the page says so. Saved cloud provider
    credentials and [DNS profiles](admin.md#dns-profiles) are unavailable until it is
    unlocked, so you have to type whatever credentials this lab needs. Follow the
    **Unlock credential storage** link in the warning to reuse the saved ones instead.
    The same warning appears, worded for that case, when a saved store cannot be read
    at all because its `LAB_DATA_ENCRYPTION_KEY` is no longer set.

    ![Credential storage locked warning](screens/credential-storage-locked.png){width=700}

Start by naming the lab:

* **Lab Name** (required) — a unique name used as the prefix for all cloud resources (letters, numbers, hyphens and underscores only).
* **Description** (optional) — a free-text summary of what the lab is for (e.g. *Kubernetes 101 workshop, June 2025 cohort*). It is shown in the [labs list](admin-lab-management.md#manage-your-labs) to help you tell labs apart, and to students on the environment picker when they request a workspace.

First you need to choose how to provide the Kubernetes cluster:

* [x] [Create New Infrastructure](#on-ovhcloud) — Provision a new cluster on a cloud provider (OVHcloud)
* [x] [Use Existing Cluster](#use-existing-cluster) — Provide a kubeconfig for an existing Kubernetes cluster

![Infrastructure selection](screens/infra-choice.png)

### Use Existing Cluster

When you choose **Use Existing Cluster**, EasyLab skips cloud provider provisioning and uses your own Kubernetes cluster. This is useful when you already have a cluster (e.g. from your organization, a local dev environment, or another cloud provider).

**What you need to provide:**

* **Kubeconfig** — Any one of:
    * Pick a **Saved cluster** — a [cluster profile](admin.md#cluster-profiles) saved earlier, so you do not provide the kubeconfig again for every lab on the same cluster, or
    * Upload a `.yaml` or `.yml` kubeconfig file, or
    * Paste the kubeconfig YAML content directly

![Providing the kubeconfig for an existing cluster](screens/byok-saved-cluster.png){width=700}

Picking a saved cluster hides the upload and paste fields — the kubeconfig comes from
credential storage instead and never reaches the browser. [**Detect from cluster**](#detect-from-cluster)
works with a saved cluster too. The lab keeps its own copy of the kubeconfig, so
deleting the profile or locking credential storage afterwards does not affect it.

**What is skipped:**

* No cloud provider credentials required
* No cluster provisioning — EasyLab does not create or manage node pools; it only
  schedules onto whatever nodes the cluster already has (optionally constrained per
  template, see below)
* The wizard goes directly to workspace and template configuration

The kubeconfig must have sufficient permissions to create namespaces, Deployments, Services, Ingresses and PersistentVolumeClaims, and (when a domain is set) to install the Traefik ingress controller and cert-manager Helm releases. [**Detect from cluster**](#detect-from-cluster) checks exactly this for you and lists anything missing.

!!! warning "The default StorageClass must be network-attached"
    Every workspace gets a persistent volume, and that volume is only as durable
    as the StorageClass behind it. If the cluster's default provisioner is
    node-local (`local-path`, `hostPath`), a workspace rescheduled onto another
    node comes back empty. **Detect from cluster** checks the default StorageClass
    and names a better, network-attached class when it is node-local; you can also
    check by hand with `kubectl get storageclass`. If needed, set `storage_class`
    on the workspace template — see [Persistence](templates.md#persistence).

#### Detect from cluster

**Detect from cluster** reads the cluster with the kubeconfig you supplied here and
fills in the settings you would otherwise look up by hand. It sits at the top of the
[HTTPS Configuration](#https-configuration-optional) step, beside the fields it fills,
rather than on this one. Nothing scans automatically; it only runs when you click the
button.

The flow is detect, review, then **Apply to this lab**. The scan only reports; the
separate **Apply to this lab** button writes the values into the fields on that step
and the workspace namespace on the next. Applied fields are highlighted, so you can see
at a glance which values came from the cluster and which you typed yourself; the
highlight clears as soon as you edit the field. Everything stays editable.

![Detect from cluster results](screens/detect-cluster-result.png){width=700}

The scan is read-only and changes nothing on the cluster. It reports:

* Connectivity, the Kubernetes version and the node count
* The ingress controller: namespace, Service name, IngressClass, and the LoadBalancer's external IP or hostname
* Whether cert-manager is installed, and in which namespace
* Existing ClusterIssuers: whether each has a DNS-01 solver, is Ready, and points at Let's Encrypt staging
* The default StorageClass and its provisioner
* Node label keys and values, offered as autocomplete suggestions in the **Node Selector** pickers
* Namespaces, and whether this lab's workspace namespace already exists
* A permissions pre-flight (`SelfSubjectAccessReview`): whether these credentials may create the Deployments, Services, Ingresses, PVCs, Secrets, ConfigMaps, ServiceAccounts, Roles, RoleBindings, Jobs and DaemonSets a workspace needs, a Role in the ingress controller's namespace for the [in-lab student portal](student-portal.md), namespaces, list nodes and StorageClasses, and create ClusterIssuers when cert-manager is present

Every check is independent. A check the kubeconfig is not allowed to make is reported
as **couldn't check** and the others still run. The panel shows one of three outcomes
per check — **found**, **not found**, or **couldn't check** — because "there is no
cert-manager" and "I may not look for cert-manager" are different answers. The panel
also raises warnings, each with an explanation (for example a non-Traefik controller, a
node-local default StorageClass, a ClusterIssuer that is not Ready, or a workspace
namespace that already exists). Nothing the scan reports blocks the wizard: **Next**
stays enabled whatever it finds.

See [Reusing components already on the cluster](#reusing-components-already-on-the-cluster)
for exactly what gets prefilled, and when it deliberately suggests nothing.

The same scan is offered on the page that
[promotes a template to a new lab](admin-lab-management.md#detect-from-cluster-on-this-page).
It differs in two ways: there is no separate **Apply to this lab** step, because that
page has no visible fields to fill, so what is found is applied as soon as the scan
returns; and the workspace namespace is reported rather than overwritten.

#### Splitting EasyLab and workspaces across node pools

If your existing cluster has more than one node pool, you can run the EasyLab
server on one and student workspaces on another:

1. **Label each pool** so pods can target it (e.g. `pool=control-plane` and
   `pool=workspaces`) — how you do this depends on where the cluster runs (for an
   OVHcloud Managed Kubernetes cluster, set it on the node pool itself; for any
   cluster you can also label nodes directly with `kubectl label nodes <node>
   pool=workspaces`).
2. **Pin the EasyLab server** by setting `nodeSelector` (and `tolerations`, if the
   pool is tainted) in the Helm chart's values — see
   [Helm Chart Deployment](helm.md#key-values). This also keeps the labs'
   [image pre-pull](admin-lab-management.md#image-pre-pull) off that pool, so
   workspace images are not cached on nodes that never run a workspace.
3. **Pin student workspaces** by setting the **Node Selector** field on each
   workspace template (under **Placement**, see above) to match the workspace
   pool's label, e.g. key `pool`, value `workspaces`.

Workspace pods only support `nodeSelector` (label matching), not tolerations, so
the workspace pool should be labeled rather than tainted.

### On OVHcloud (Create New Infrastructure)

When creating new infrastructure, you choose OVHcloud as the cloud provider. Most of the
configuration is preconfigured; the one value you need to supply is the **VLAN ID** for the
private network EasyLab creates — any ID that is free in your OVHcloud project.

??? info "Others parameters can be overridden if needed"

    | Category | Parameter                       | Description                                              |
    |----------|----------------------------------|---------------------------------------------------------|
    | Network | | |
    | | Gateway Name             | The name of the network gateway                          |
    | | Gateway Model            | The model of the network gateway                         |
    | | Private Network Name     | The name of the network private network                  |
    | | VLAN ID                  | VLAN ID assigned to the private network EasyLab creates  |
    | | Region                   | The region of the network                                |
    | | Mask                     | The mask of the network                                  |
    | Node Pool | | |
    | | Name                   | The name of the node pool                                |
    | | Flavor                 | The flavor of the node pool                              |
    | | Desired Node Count     | The desired number of nodes in the node pool             |
    | | Min Node Count         | The minimum number of nodes in the node pool             |
    | | Max Node Count         | The maximum number of nodes in the node pool             |

### Configure workspaces

Student workspaces run as pods provisioned directly on the lab's Kubernetes
cluster — there is no separate IDE server or database to configure. They run
**code-server** by default, or **OpenChamber** for a lab about working with an AI
coding agent (set per template with `ide:` — see
[AI labs with OpenChamber](templates.md#ai-labs-with-openchamber)). On the
**Workspace** step you only set:

* **Workspace Namespace** (optional) — the Kubernetes namespace student
  workspaces are created in. Defaults to `workshops`.
* **Deploy a dedicated student portal in this lab** — checked by default. Runs
  the student portal inside the lab's own cluster, on the lab's domain itself,
  instead of sending this lab's students to the central instance. They can then
  keep working while the admin instance is unreachable. Uncheck it to keep this
  lab on the central student space; either way it can be changed later from the
  lab's page. See [In-lab student portal](student-portal.md).
* **Bake devcontainer images automatically** — unchecked by default. See
  [Baking devcontainer images automatically](#baking-devcontainer-images-automatically)
  below.

![Workspace step with the student portal and automatic baking options](screens/student-portal-option.png){width=700}

#### Baking devcontainer images automatically

**Bake devcontainer images automatically** pre-bakes every devcontainer template of
the lab as soon as its cluster is up: each one is built once and pushed as an
ordinary image, so students pull a ready image instead of building the devcontainer
in their own workspace. It is a setting of the lab rather than of one template, which
is why it sits on this step and not on the next. Without it, the same thing is one
click per template on the lab's detail page once the lab exists — see
[Pre-baking a devcontainer template](admin-lab-management.md#pre-baking-a-devcontainer-template)
for what a bake does and requires.

* The lab is reported ready without waiting for the bakes. They run in the
  background, and each template's card on the lab's detail page shows its progress.
* A bake that cannot start (no domain for an in-cluster cache registry, for
  instance) or that fails never fails the lab: the template's card shows why, and
  **Rebuild** retries it.
* The setting is kept on the lab, where it becomes the default of the same checkbox
  in the [Add Template drawer](admin-lab-management.md#add-a-template-to-an-existing-lab).
* Plain (non-devcontainer) templates are unaffected.

#### The Templates step

On the **Templates** step you define **one or more** workspace templates
for the lab. A template is one kind of workspace: the editor a student opens in
their browser, optionally with your exercises repository already cloned, and how
big it is. One template is enough for most workshops.

The step starts with **How do you want to define your workspace?**, where you pick
the source first: **From a devcontainer**, **Build with a form** or **Paste YAML**.
The step opens on **From a devcontainer**, the import panel described in
[Workshops with a devcontainer](#workshops-with-a-devcontainer); click **Build with
a form** to get the fields and **Start from** cards below.

Every field on this step is optional. A template you leave alone gives students
**code-server** (VS Code in the browser) on `codercom/code-server:latest`, with
500m CPU, 1Gi of memory and a 5Gi volume that keeps their work across restarts.
The **What students will get** card at the top of each template says so as you
type, defaults included, so you can see what you are shipping without reading
back through the fields.

![Workspace template selection](screens/templates.png)

##### Start from

In **Build with a form** mode, the row of cards above the template fills it in with a setup that already works,
ready to edit. Each one matches a recipe in
[Workspace template examples](templates.md):

| Card | What it gives you |
|---|---|
| **Blank workspace** | VS Code in the browser, nothing cloned. ([Minimal](templates.md#minimal)) |
| **Git workshop** | Clones your exercises repo and opens a subfolder. ([A git-backed workshop](templates.md#a-git-backed-workshop)) |
| **Workshop + database** | Adds a PostgreSQL sidecar each student gets their own copy of. ([A database sidecar](templates.md#a-database-sidecar)) |
| **Docker in a workspace** | A Docker-in-Docker sidecar, for a lab about building images. ([Docker inside a workspace](templates.md#docker-inside-a-workspace)) |
| **AI agent lab** | OpenChamber instead of VS Code. You supply the image. ([AI labs with OpenChamber](templates.md#ai-labs-with-openchamber)) |

Picking a card replaces the template below it and opens the groups it wrote into,
so you can see what it did. It asks first if you have already filled anything in.

##### The three visible decisions

These are the ones that change what a student sees, so they are always on screen:

1. **Name it** — the name and description students see when they pick a
   workspace (e.g. *Go 1.26 + Postgres*). The name must be unique within the lab.
   Add a **Resource link** (optional) — the `http://` or `https://` address of the
   slides or website that go with this template (e.g. `https://example.com/slides`).
   Students see it as a **Slides** row on the template's tile in the
   environment picker, as an **Open slides** button on their **My workspaces**
   cards, and inside their IDE.
   Links without a scheme, other schemes such as `javascript:` or `ftp:`, and links
   with a username or password are rejected when the lab is saved. In YAML the key
   is [`resource_link`](templates.md#key-reference).
   Tick **Draft — hidden from students until you publish it** to create the
   template without exposing it: no student sees it or can request a workspace on
   it, while you launch a trial workspace on it from the lab page with **Try it**
   and publish it once it works. Leave it unticked — the default — and the
   template is live as soon as the lab is. In YAML the key is
   [`draft`](templates.md#hiding-a-template-until-it-works).
2. **Editor** — **VS Code in the browser** (code-server, the default) or **An AI
   coding agent** ([OpenChamber](templates.md#ai-labs-with-openchamber), for a lab
   about working with an agent). OpenChamber publishes no image, so picking it
   makes **Image** required and withdraws the fields it cannot honour — VS Code
   extensions and the repo subfolder — rather than letting you set something that
   would be rejected on save.
3. **Exercises repository** (optional) — a repo cloned into the workspace on first
   start, into an empty workspace only. **branch** clones a specific branch;
   **subfolder** opens a subdirectory. Tick **Shallow clone** to clone only the
   latest commit: faster on a large repo, but the student gets no git history
   (see [Faster first start](templates.md#faster-first-start)).

##### The rest, grouped by what it is for

Everything else sits in five collapsed groups, each naming what is inside. All of
it is optional.

**Size & storage**

* **CPU / Memory / Disk Size** — resource requests for the workspace pod (e.g. `500m`, `1Gi`, `5Gi`). Disk Size sizes the workspace's persistent volume and defaults to 5Gi.
* **CPU Limit / Memory Limit** — override the pod's resource limit independently of the request above. Left blank, the limit matches the request. See [Workshops with a devcontainer](#workshops-with-a-devcontainer) for why a devcontainer template in particular benefits from setting these explicitly.
* **Storage Class** — the StorageClass backing that volume. Leave it empty to use the cluster's default, which is correct on OVHcloud and Azure; set it on a bring-your-own cluster whose default provisioner is node-local. See [Persistence](templates.md#persistence).
* **Ephemeral** (checkbox) — drop the persistent volume entirely. Student work then lives on the node and is **lost whenever the pod is rescheduled**, so reserve it for throwaway labs and very large Azure cohorts (see [Persistence](templates.md#persistence)). It cannot be combined with Disk Size or Storage Class.

![Workspace storage options](screens/template-storage-options.png){width=700}

**Setup on start**

* **Startup Script** — shell commands run (best-effort) on start, *before* the IDE opens: install tools, configure the shell, run a bootstrap. Failures are shown in `kubectl logs` but never block the workspace from opening. Every student pays this cost on every start, so bake anything slow into an image instead.
* **Dotfiles Repository** — cloned to `~/.dotfiles`; its `install.sh` / `setup.sh` / `bootstrap.sh` is run if present.
* **Extensions** — comma-separated VS Code extension IDs installed on start. VS Code editors only.
* **Run the repository's folder-open tasks automatically** (checkbox) — runs the `"runOn": "folderOpen"` tasks of the repo's `.vscode/tasks.json` as soon as the IDE opens. It turns workspace trust off for the **whole IDE session**, so any folder a student clones later also runs its own folder-open tasks unprompted. It reaches new workspaces only; recreate an existing one to apply it. Hidden for an AI-agent template. See [Automatic tasks on open](templates.md#automatic-tasks-on-open).
* **Environment Variables** — passed to the workspace container.

**Image & private access**

* **Image** — a container image override. Defaults to `codercom/code-server:latest`; **required** when the editor is an AI agent, which has no default to fall back to.
* **Home Directory** — AI agent workspaces only: the home directory inside your own image, where the workspace volume is mounted. Upstream's OpenChamber image uses `/home/openchamber`; set this only if yours is built on another base. See [If your image is not built from upstream's Dockerfile](templates.md#if-your-image-is-not-built-from-upstreams-dockerfile).
* **Git credential** — the credential (from **Private repositories & registries**, below the templates) that unlocks a **private** Exercises repository. Define a single git credential and it is wired into every template with a private repo automatically; add more than one and pick the right one per template here.

**Extras**

* **Sidecars** — extra containers in the workspace pod (name / image / ports / env), reachable from the IDE at `localhost:<port>` — e.g. a `postgres:16` database. Each student gets their own. A sidecar can also be marked **privileged** and given extra **capabilities** (e.g. `SYS_ADMIN`) — needed to run **docker-in-docker** (see below).
* **Mounts** — mount an existing **ConfigMap** or **Secret** into the workspace container. The referenced object **must already exist** in the workspace namespace, or the pod won't start.

**Placement**

* **Node Selector** — pin this template's workspace pods to nodes carrying specific labels, e.g. a dedicated `pool: workspaces` node pool. Useful when you want student workspaces scheduled onto different nodes than the EasyLab server itself — see [Splitting EasyLab and workspaces across node pools](#splitting-easylab-and-workspaces-across-node-pools). The group appears only on [Use Existing Cluster](#use-existing-cluster) labs: **Create New Infrastructure** provisions a single node pool, so there is no second pool to pin anything to.

##### More than one template, and the other ways in

Use **Add another template** to define a second one: students then choose when
they open the lab, and can request **one workspace per template**, so several
templates let them get several workspaces in the same environment. If no template
is defined at all, a `default` code-server workspace is used.

The form is checked when the lab is created, with the same rules the YAML editor
applies: duplicate template names, an agent template with no image, **Ephemeral**
combined with a Disk Size, or a Git Repository that is not a URL are refused with
an explanation rather than producing a lab that breaks when the first student
asks for a workspace.

At the top of the step, **How do you want to define your workspace?** offers three
ways to define it, in this order:

* **From a devcontainer** (selected when the step opens) — import a workshop
  repository's `.devcontainer`; see
  [Workshops with a devcontainer](#workshops-with-a-devcontainer).
* **Build with a form** — the fields described above, with the **Start from** cards.
* **Paste YAML** — edit the templates as YAML directly; see
  [Editing templates as YAML](#editing-templates-as-yaml).

A template can also build its workspace from a workshop repository's
`devcontainer.json` instead of an **Image** — see
[Workshops with a devcontainer](#workshops-with-a-devcontainer).

#### Editing templates as YAML

At the top of the **Templates** step, pick **Paste YAML** to edit the lab's
workspace templates directly instead of filling in the form — useful for labs
with several templates, for reusing a previous workshop, or for keeping the
configuration in a git repository. It is also the only place to reach the keys the
form does not expose: `vscode_settings`, `image_pull_secrets` and the
`devcontainer` block. A template saved from the form carries none of those, so
editing a template that uses one here and saving it from the form drops it.

```yaml
workspace_templates:
  - name: go-workshop
    image: ghcr.io/myorg/go-workshop:latest
    git_repo: https://gitlab.com/user/workshop.git
    git_branch: main
    git_folder: exercises
    cpu: "2"
    memory: 4Gi
    disk_size: 10Gi
    startup_script: |
      sudo apt-get update && sudo apt-get install -y jq
    dotfiles_repo: https://github.com/you/dotfiles
    extensions:
      - golang.go
    env:
      DOCKER_HOST: tcp://localhost:2375
    sidecars:
      - name: db
        image: postgres:16
        ports: [5432]
        env:
          POSTGRES_PASSWORD: postgres
        privileged: false
        capabilities: [SYS_ADMIN]
    mounts:
      - type: configmap   # configmap | secret
        name: my-config
        path: /etc/config
  - name: minimal
```

The keys are exactly the fields described above, and only `name` is required.

* **Switching to Paste YAML** seeds the editor from whatever the form currently
  holds, so you can fill in the easy parts first and then hand-edit. With nothing
  filled in yet you get a commented skeleton listing every supported key.
* **YAML is authoritative.** While **Paste YAML** is selected, the form fields are
  ignored when the lab is created — switching back to **Build with a form** does
  *not* carry your YAML edits over.
* **Validate** checks the document without creating anything. Unknown keys are
  rejected rather than ignored, so a typo like `imagee:` is reported instead of
  silently dropping the image from the lab.
* **Insert skeleton** replaces the editor with the commented template, and
  **Upload file** loads a `.yaml` file from disk.
* Invalid YAML fails the lab creation itself, so a broken document can never
  produce a half-configured lab.

To reuse the templates from an existing lab, use **Export Templates YAML** on the
[labs list](admin-lab-management.md#manage-your-labs) to download its `workspace-templates-<stack>.yaml`,
then load it with **Upload file**. Only the templates are exported — credentials
are never included.

See [Workspace template examples](templates.md) for complete, copy-pasteable
documents: git-backed workshops, database sidecars, docker-in-docker, mounts, and
the gotchas each one comes with.

#### Workshops with a devcontainer

If the workshop repository already ships a `.devcontainer/devcontainer.json`, a
template can build the workspace from it instead of naming an **Image**. The
devcontainer is built inside each student's workspace on first start, so the
workshop's own `Dockerfile` and `features` work as written.

The **Templates** step opens on **From a devcontainer** (if you have switched away, choose it again at the top of the step):

1. Give the workspace a **Template name** — this is how students see it, and it
   must be unique within the lab. It is lowercased with dashes for anything else,
   so `Day Two` becomes `day-two`. The devcontainer's own `name` is only a display
   string and is often identical across repositories, so importing two of them
   without naming them yourself would collide.
2. Optionally add a **Description** — shown to students when they pick a template.
   Left blank, the student picker falls back to showing the IDE, resources and repo
   instead, which is a poor substitute for explaining what the template is for.
3. Choose **Git repository** (EasyLab clones the repo and finds the
   `devcontainer.json`) or **Upload** (a `devcontainer.json`, or a repository
   `.zip`). EasyLab performs this clone itself, so the URL has to be `http(s)` on
   a public host — an `ssh://` or private-network URL is refused here, though it
   remains fine as the template's own repository (see
   [Importing a devcontainer](templates.md#importing-a-devcontainer)). **Upload**
   is the way in for a repository EasyLab cannot reach.
4. Choose a **Cache registry**: **Host in-cluster**, the default, has EasyLab
   provision the registry itself, in the lab's own cluster — no address or cache
   credential to fill in. **External registry** requires a **Cache registry
   address**.
   Either way, if the devcontainer builds from a **private base image** (or,
   with an external registry, pushes to a **private cache**), choose a registry
   credential from the **Credentials** section under **Registry credential for
   the build** — with a single registry credential it is applied automatically.
   envbuilder pulls the base image (and pushes the cache) with it, inside each
   student's pod and in a bake; without it the pull falls back to anonymous and
   the build fails.
5. If the workshop repository is **private**, add a git token in **Private
   repositories & registries** and choose it under **Git credential** — with a single git credential it is
   applied automatically. The same credential reads the devcontainer during import and,
   baked into the template, clones the repo in each student's workspace.
6. Optionally open **Advanced options** to override **CPU / CPU Limit / Memory /
   Memory Limit** for the built workspace. These override whatever the
   devcontainer's `hostRequirements` would otherwise set. Left entirely blank,
   EasyLab defaults to 500m CPU (limit 2) / 2Gi memory / 5Gi ephemeral storage —
   layer extraction is CPU- and disk-heavy under concurrent load, so a workshop
   with many students starting at once should size these explicitly.
7. Click **Import** — this step is required. EasyLab turns the devcontainer into a
   workspace template and lists anything in it that will not take effect. The wizard
   will not advance to the next step until the import has run, since the import is
   what generates the workspace the lab is created from.
8. Click **Review generated YAML** to open the result in the editor, adjust it if
   needed, then finish the wizard.

The import is a starting point, not a black box — what it produces is ordinary
template YAML you can change.

This whole step is also available on an existing lab: **Add Template** on a lab's
detail page opens the same editor, with the same options. See
[Add a template to an existing lab](admin-lab-management.md#add-a-template-to-an-existing-lab).

The image the devcontainer builds carries no IDE, so code-server is injected
into it. This is independent of the devcontainer's own base image, with one
catch — that base must be **glibc**-based, since code-server's bundled Node does
not run on Alpine/musl. If the workspace container exits with `no such file or
directory`, this is why.

!!! danger "A cache registry is required"
    Devcontainer templates must have a cache registry, one way or the other.
    Layers are cached there and pushed after the first build, so the first
    workspace pays for the build and the rest start from the cache. Without
    one every student rebuilds the whole devcontainer from scratch, which
    turns a seconds-long start into a minutes-long one for each of them.

    **Host in-cluster** needs nothing further — EasyLab provisions the
    registry in the lab's own cluster and it disappears when the lab is
    destroyed. It requires authentication, but EasyLab generates those
    credentials itself and supplies them wherever the registry is used, so
    there is no credential to create or choose for the cache. A **private
    base image** is a separate matter: it still needs its own registry
    credential, chosen under **Registry credential for the build**.

    **External registry** needs the credentials Secret created in the
    workspace namespace beforehand:

    ```bash
    kubectl create secret docker-registry regcred \
      --docker-server=registry.example.com \
      --docker-username=<user> \
      --docker-password=<token> \
      --namespace=workshops
    ```

    Then choose it under **Registry credential for the build** (or leave the picker
    on **Auto** if it is your only registry credential). A public cache registry
    with a public base image needs no Secret.

!!! warning "Not every devcontainer can be used"
    Devcontainers built on **docker-compose** (`dockerComposeFile`) are rejected:
    the workspace is built as a single image, not a set of orchestrated services.
    A hand-written `sidecars:` block is the nearest equivalent. `forwardPorts`,
    `mounts`, `privileged` and `postStartCommand` are also not applied — the
    import lists them so you can decide what to do. See
    [Devcontainer workshops](templates.md#devcontainer-workshops) for the full
    breakdown of what is honoured.

!!! tip "Installing system tools"
    Startup scripts run as the workspace user, which has passwordless `sudo`, so `sudo apt-get install …` works. For anything slow or large, bake it into a **custom image** instead so students don't wait for it on every start, and set that image as the template **Image**:

    ```dockerfile
    FROM codercom/code-server:latest
    USER root
    RUN apt-get update && apt-get install -y golang nodejs && rm -rf /var/lib/apt/lists/*
    USER coder
    ```

    Build, push to a registry your cluster can pull from, and set **Image** to it.

!!! tip "Docker inside a workspace (docker-in-docker)"
    Managed clusters (OVHcloud, AKS) run **containerd**, not Docker, so there is no host Docker socket to reuse. To give students a working `docker`, run a **Docker-in-Docker sidecar** and point the workspace CLI at it:

    * **Sidecar** — name `docker`, image `docker:dind`, port `2375`, env `DOCKER_TLS_CERTDIR=` (empty, disables TLS), **privileged** ✅ (dind requires it; capability `SYS_ADMIN` alone is not enough for full dind).
    * **Env** (on the template) — `DOCKER_HOST=tcp://localhost:2375`.
    * **Startup Script** — install the CLI (`sudo` is available in the workspace):

    ```bash
    sudo apt-get update && sudo apt-get install -y docker.io
    until docker info >/dev/null 2>&1; do sleep 2; done
    ```

    Each workspace then gets its **own isolated** Docker daemon. ⚠️ Privileged containers can escalate to the node — only enable this on a trusted workshop cluster you control. For an unprivileged alternative, use `docker:dind-rootless` with the right capabilities, or install a Sysbox/Kata RuntimeClass on the cluster.

#### HTTPS Configuration (Optional)

The wizard step asks one question — **"How will students reach their workspaces?"** —
with three choices:

* **Quick start** — no domain. Workspaces fall back to [nip.io](https://nip.io)
  wildcard DNS over the ingress controller's LoadBalancer IP, serving each workspace at
  `http://{workspace}.{ingressIP}.nip.io`. Needs no DNS setup at all, which makes it
  convenient for quick or throwaway labs, but it is **plain HTTP with no TLS**.
* **Custom domain — automatic** (recommended) — you own a domain and also configure a
  [DNS provider](#dns-provider-optional) below. EasyLab creates the DNS records and a
  single wildcard TLS certificate for you.
* **Custom domain — manual DNS** — you own a domain but manage DNS yourself. See the
  warning below before picking this for a large lab.

Picking either custom-domain option reveals:

* **Domain Name** — the base FQDN for the lab (e.g. `lab.example.com`). Each student workspace gets a subdomain (`{workspace}.{domain}`), served over HTTPS.
* **Contact email** — used only if a Let's Encrypt certificate needs attention; not shown to students.

!!! warning "Manual DNS needs a wildcard record you create yourself"
    Workspace URLs are `{workspace}.{domain}`, so **nothing resolves without a wildcard
    record**. With "Custom domain — manual DNS", EasyLab cannot create that record for
    you — you must add `*.<domain> → <ingressIP>` in your DNS zone once the lab is
    provisioned. Until you do, workspace URLs return NXDOMAIN and their certificates
    stay pending forever, because cert-manager's HTTP-01 self-check fails on the very
    same lookup. The wizard shows this same guidance inline as soon as you pick that
    option.

    If the lab has its own [student portal](student-portal.md) (the default), add a
    second record for the domain itself, `<domain> → <ingressIP>`: the portal is served
    there, and a wildcard record does not match it.

![DNS configuration](screens/dns-config.png)

With **Custom domain — automatic**, the **Saved DNS profile** dropdown lets you reuse
credentials saved on the [DNS profiles](admin.md#dns-profiles) page instead of typing
them again. Picking a profile selects its DNS provider, fills in the DNS zone when the
profile has a default one and the field is still empty, and hides the credential fields.
Choose **Enter credentials manually** to type them for this lab only. If the dropdown
reports that saved profiles are locked, [unlock credential storage](admin.md#credential-storage)
first. When you retry or recreate a lab that was created from a profile, the wizard
selects that profile again if it still exists.

On **Create New Infrastructure**, that question and the domain fields under it are all
the step asks. EasyLab is building the cluster, so nothing can already be installed on
it: there is no ingress controller or cert-manager to reuse, and the single node pool it
provisions leaves node selectors with nothing to pin to. Rather than ask, the step states
what it will install — Traefik for ingress, and cert-manager for TLS once a domain is set.
In Quick start mode there are no certificates to issue, so cert-manager is skipped
entirely. On a [Use Existing Cluster](#use-existing-cluster) lab you get those choices
instead; see [Reusing components already on the
cluster](#reusing-components-already-on-the-cluster) below.

An **Advanced options** section holds the **Wildcard Domain** override. It only
appears for **Custom domain — automatic** with the **Wildcard record** DNS strategy
(see [ExternalDNS](#externaldns-optional) below) — that override has no effect in any
other mode, so the wizard hides it rather than show a field that silently does nothing.

The following components are deployed into the cluster:

* **Traefik** — Kubernetes ingress controller (gets its own LoadBalancer IP, exported as `ingressIP`). Installed whether or not a domain is set, since the nip.io fallback routes through it too.
* **cert-manager** — automates TLS certificate issuance from Let's Encrypt. Installed only when a domain is set; the nip.io fallback has no certificates to issue.

!!! tip "Changing these settings later also fixes workspaces that already exist"
    Adding a DNS provider, or correcting a `ClusterIssuer` name, used to help only
    workspaces created afterwards — existing ones kept the certificate configuration
    they were born with. They are now reconciled against the lab's current settings
    whenever a student opens their workspace, without changing the workspace URL. See
    [Certificates repair themselves](admin-lab-management.md#certificates-repair-themselves).

!!! note "Destroying a lab never removes shared Traefik, cert-manager, or DNS-01 infrastructure"
    Whether triggered manually or by [scheduled lab deletion](#lab-deletion),
    destroying a lab always leaves its Traefik and cert-manager installations (and
    their namespaces) in place, even if this lab created them — and the same goes
    for the DNS-01 plumbing above: the ClusterIssuer, the DNS credential secret,
    and (for OVH) the solver webhook and its RBAC grant. This matters most on
    [Use Existing Cluster](#use-existing-cluster) setups, where other labs on the
    same cluster keep reusing all of it exactly as described above — destroying
    one lab, including whichever lab originally set DNS-01 up, can never take
    down ingress, TLS, or certificate issuance for the others. A lab that reuses
    infrastructure it never installed itself — because Traefik or cert-manager
    were already on the cluster, or because it runs without a domain — is
    unaffected by this and destroys normally. On a dedicated **Create New
    Infrastructure** cluster this has no visible effect either, since the
    underlying Kubernetes cluster is destroyed anyway.

    The **workspace namespace** is preserved on the same terms, but only while
    another lab is actually in it: deleting a namespace a sibling lab shares would
    take that lab's workspaces, volumes, portal and wildcard certificate with it.
    A lab alone in its namespace still removes it, so an ordinary destroy does not
    leave a namespace and its volumes behind. Labs created on a shared cluster get
    [a namespace each](#running-a-second-domain-on-the-same-cluster) anyway, so
    this applies mainly to labs that were already sharing one.

    A lab with **its own ClusterIssuer and credential secret** — see [how
    certificates are issued on a shared
    cluster](#how-certificates-are-issued-on-a-shared-cluster) — is the one
    exception that destroys them with itself. Nothing else references them, so
    leaving them would strand a dead issuer and a live copy of that lab's DNS
    credentials on the cluster. The shared solver webhook is still left alone.
    cert-manager's own ACME account key for that issuer (a Secret named after it,
    in the cert-manager namespace) is not Pulumi's to delete and does stay behind;
    it is an account key, not provider credentials, but it accumulates one per lab
    on a long-lived cluster.

!!! warning "What the shared-cluster checks can and cannot see"
    EasyLab decides what a lab shares by comparing it against the labs **in its own
    job history**. Three cases fall outside that, and in each the namespace is
    treated as this lab's alone and removed with it:

    * a workspace namespace that already existed on the cluster before any lab used
      it — including one **Detect from cluster** offered you, since it offers a
      namespace precisely because it exists;
    * a lab created by a *different* EasyLab instance pointed at the same cluster;
    * a lab whose job record was pruned, or lost with the data directory.

    Clusters are matched on their API server address, normalised for case, default
    port and trailing slash. Two kubeconfigs that name one cluster differently in
    substance — an IP in one and a DNS name in the other — still read as two
    clusters, and then neither lab is protected from the other. Use the same
    [cluster profile](admin.md#cluster-profiles) for every lab on a cluster and this
    does not arise.

    Also note that the **first** lab on a cluster keeps the provider-wide
    `dns-credentials-<provider>` secret, which is deliberately never destroyed — so
    its DNS credentials remain in the cert-manager namespace even after it is the
    last lab to go. Remove it by hand when retiring a cluster.

!!! note "The nip.io fallback needs a routable LoadBalancer IP"
    nip.io resolves an IP embedded in the hostname, so the fallback only applies when
    the ingress controller has an external **IP**. On a cluster whose LoadBalancer
    exposes a hostname instead, or with no ingress controller, workspaces stay
    cluster-internal and the lab's base URL shows as empty.

![DNS configuration](screens/dns.png)

After `pulumi up` completes, the stack output `ingressIP` is printed. **You must create a DNS A record** pointing `<domain> → <ingressIP>` in your DNS provider before the TLS certificate can be issued.

!!! warning "TLS certificates and large labs"
    **Without a DNS provider**, each student workspace obtains its **own** Let's Encrypt
    certificate for its subdomain. Let's Encrypt limits issuance to about **50
    certificates per week per registered domain** — and that budget is shared across
    every subdomain of it, including services unrelated to EasyLab. A large lab (many
    students × templates) can exceed the limit, and some workspaces then fail to get
    TLS. Mitigations:

    * **Configure a DNS provider** (below). EasyLab then issues a single wildcard
      certificate for `*.<domain>` that every workspace shares — one certificate per
      lab instead of one per workspace. This is the recommended fix.
    * Keep labs modest, or spread them across more than one domain.
    * Use the Let's Encrypt **staging** issuer while testing (no rate limit; browsers show an untrusted cert).

!!! note "Opening a workspace"
    A workspace only shows the **Open** button once its IDE is actually serving (a
    readiness probe gates it), so a workspace running a long startup script stays in
    the "starting" state until setup finishes — avoiding a connection-refused click.

#### Reusing components already on the cluster

These controls appear on [Use Existing Cluster](#use-existing-cluster) labs only, where
your cluster may already be running Traefik or cert-manager and may have more than one
node pool.

![Ingress and cert-manager toggles on an existing cluster](screens/dns-config-byok.png)

Two infrastructure toggles sit in the main flow, not tucked behind a click, so you
can find them even if you're just skimming: **Ingress Controller** (always shown) and
**cert-manager** (shown once a custom domain is selected — it has nothing to do in
Quick start mode). Both default to "install a new one"; switch to "use existing" if
your cluster already has one, and the reuse-only overrides appear (**Controller Service
Name** and **Ingress Class**, which defaults to `traefik`).

**Ingress Namespace** and **cert-manager Namespace** are offered either way, because
the namespace means something in both modes:

| Mode | What the namespace field means |
|---|---|
| **Install** | Where EasyLab creates the component. The namespace is created if it does not exist. For cert-manager this also places the DNS-01 solver webhook and the DNS credential secret, which must live beside it. |
| **Use existing** | Where EasyLab looks the component up — the namespace holding the ingress controller's Service, or the one cert-manager is running in. |

Both default to the conventional names (`traefik` and `cert-manager`) when left empty,
so leave them alone unless your cluster has a naming convention to respect — a cluster
where `traefik` is already taken by something else, or one where platform components
all live in a single namespace.

The lab's **Ingress Class** is honoured by workspace, portal and registry Ingresses
alike, so reusing a non-Traefik controller such as ingress-nginx works: set the class
to match. One limitation remains: in **Quick start** (nip.io) mode the lab's base URL is
still derived from the ingress controller in Traefik's conventional location, so a lab
whose controller sits in another namespace — whether reused there or installed there —
*and* which has no domain will not show a nip.io base URL. The workspaces themselves
still get their nip.io addresses; it is the lab-level base URL that is missing. Use a
custom domain, or leave the namespace at its default, if you want it.

[**Detect from cluster**](#detect-from-cluster) fills these in for you:

* The ingress namespace, Service name and class, and **Ingress Controller** switched to "use existing" — only when it actually found a controller. If the probe was denied it suggests nothing, rather than proposing a new install over a controller it could not see.
* **Existing ClusterIssuer Name**, along with **Custom domain — automatic** and **Already configured** — only from an issuer that is both Ready and has a DNS-01 solver (see the note below). An issuer like that can only serve a domain you own, so applying it moves the lab off Quick start; the domain itself and the DNS credentials are still yours to fill in.
* The workspace namespace — only when that namespace already exists.
* A network-attached alternative when the default StorageClass is node-local. This is shown as panel text only: templates are defined later, on step 6, so set `storage_class` there.

When installing (not reusing) either component, a **Node Selector** field appears
underneath it — **Traefik Node Selector** and **cert-manager Node Selector**. Add
key/value label pairs to pin that component's pod to nodes carrying those labels,
the same mechanism used for [workspace template node
selectors](#splitting-easylab-and-workspaces-across-node-pools), applied here to the
ingress controller and cert-manager themselves rather than to student workspaces.
Useful for keeping shared infrastructure pods off a tainted or GPU-flavored node
pool, or for co-locating them with a specific pool for cost or locality reasons.

!!! note "Reusing cert-manager across labs on the same cluster"
    Picking **Use existing cert-manager** together with **Custom domain — automatic**
    reveals **Is DNS-01 already set up on this cert-manager?**. Choose **Already
    configured** if an earlier lab on this same cluster already created the
    ClusterIssuer, DNS-01 webhook, and credential secret — EasyLab then skips
    recreating them (which would otherwise conflict) and reuses them as-is. You still
    fill in the DNS provider, zone, and credentials below: this lab still needs its
    own DNS A-record created, since every lab has its own domain and ingress IP.
    Leave it on **Set it up for me** (the default) for the first lab on a cluster, or
    if you're not sure.

    You rarely have to set this by hand: as described in [Running a second domain on
    the same cluster](#running-a-second-domain-on-the-same-cluster) below, EasyLab
    recognises a cluster that already has a lab on it and switches this on for you.

    Choosing **Already configured** also reveals **Existing ClusterIssuer Name**.
    EasyLab requests certificates from a ClusterIssuer named `letsencrypt-prod` by
    default and, on a fresh cert-manager, creates one under that name itself — but
    here it is skipping that creation and reusing whatever already exists. If the
    existing ClusterIssuer was created under a different name (for example, by a
    Helm-based install that names it after its DNS provider), set this field to that
    exact name. A mismatch here doesn't fail loudly: cert-manager's
    `CertificateRequest` just stalls waiting for an issuer that doesn't exist, no
    certificate is ever issued, and the ingress controller falls back to serving its
    own self-signed default certificate instead.

    **Detect from cluster** lists the cluster's ClusterIssuers with their DNS-01 and
    Ready state, and fills this field only from one that can actually issue the lab's
    wildcard certificate. An issuer that is stalled or has only an HTTP-01 solver is
    listed but never filled in. Applying one also selects **Custom domain —
    automatic** and **Already configured**, because this field is only reachable
    there and a DNS-01 issuer has nothing to issue for a Quick start lab. The Apply
    note says so before you press it, and the domain mode stays editable afterwards.

#### Running a second domain on the same cluster

Several labs, each with its own domain, can share one [Use Existing
Cluster](#use-existing-cluster) Kubernetes cluster. EasyLab sets this up for you: when
you deploy a lab onto a cluster that already has a lab on it, it recognises the cluster
(by its API server, or by the [cluster profile](admin.md#cluster-profiles) you picked)
and adjusts the new lab before any infrastructure is created. The lab page lists every
change it made under **This cluster already hosts another lab**.

What it changes:

* **A workspace namespace of its own**, derived from the lab's stack name — `workshops-<stack>`, falling back to a unique suffix if that is taken too. This is the change that makes a second domain possible at all. Each lab's wildcard certificate is named `easylab-wildcard-tls` inside its namespace, and one certificate cannot cover two unrelated domains, so two labs sharing a namespace would fight over it. Separate namespaces also keep each lab's student workspaces, volumes and image registry apart. A namespace you set yourself is respected, unless another lab already holds it.
* **Reuse of the ingress controller and cert-manager** already on the cluster, instead of installing a second copy. A second install fails outright, because the Helm release names are fixed. A namespace you typed next to **Install** is replaced by the namespace the sitting lab's components actually run in — it was a target to create, and once the lab is reusing instead of installing, nothing of yours is there to find.
* **A DNS-01 setup of its own** — its own ClusterIssuer and its own credential secret, reusing only the cluster-wide solver webhook. See below. Recreating the solver webhook, or the fixed-name `dns-credentials-<provider>` secret, is what produces a `had an apply conflict` failure: those are one object per cluster, and the second lab's deployment cannot take fields the first lab's owns.

Each lab still gets its own A-records, since each has its own domain and ingress IP, and
you still fill in the DNS provider, zone and credentials.

##### How certificates are issued on a shared cluster

**Every lab on a shared cluster gets its own `ClusterIssuer`.** As long as you enter
DNS credentials for the lab, EasyLab creates an issuer named after it —
`easylab-<stack>-<id>` — together with its own credential secret
`dns-credentials-<provider>-<stack>-<id>`, and reuses only the cluster-wide DNS-01
solver webhook. It does this even when the sitting lab's issuer is there and its
credentials would have worked.

One issuer per lab, rather than one shared issuer, because the issuer is the single
object every workspace certificate on the cluster points at:

* Destroying, rolling back or retrying any lab can then never take away the issuer the
  *other* labs request certificates from. A failed lab's rollback removes its own
  ClusterIssuer while leaving cert-manager, the solver webhook and the credential
  secret standing — and a lab pointed at an issuer that is gone fails completely
  silently: it deploys clean, nothing errors, and every certificate sits for ever on
  `Referenced "ClusterIssuer" not found`.
* A `ClusterIssuer` carries exactly one DNS-01 solver with one credential secret
  reference, so each lab's certificates are issued with the credentials you entered
  for *that* lab — not with another lab's. Two domains in zones needing different
  provider keys (a per-zone OVH consumer key, say) therefore share a cluster without
  any special handling. Sharing an issuer across them could not work: the solver would
  answer the ACME challenge with the other account's keys and OVH would return
  `404 Client::NotFound: "This service does not exist"` for a zone that account does
  not hold — again with a green deploy and no certificate.
* The credential secret is per-lab for the same reason the issuer is. Recreating the
  one fixed-name `dns-credentials-<provider>` secret is what produces the
  `had an apply conflict` failure.

The solver webhook is the one piece that *is* shared: it is cluster-wide and serves any
number of issuers, each carrying its own credentials. Only the lab that installs it may
install it — its namespace, Helm release and secret-reader RBAC grant all carry fixed
names. That grant covers every secret in the cert-manager namespace, so it already
covers each joining lab's own credential secret.

This **overrides an explicit Already configured choice**, including one applied by
[Detect from cluster](#detect-from-cluster). The notice on the lab page says when the
override happened and why.

**If you leave the DNS credentials blank**, there is nothing to build an issuer from, so
the lab reuses the sitting lab's issuer and its certificates are issued with that lab's
credentials. This is the only case where adoption still happens, and because adopting an
issuer that is not there is silent, EasyLab reads the cluster's ClusterIssuers first:

| The named issuer | What happens |
|---|---|
| **Present**, with a DNS-01 solver | Reused — whether or not it is Ready yet. An issuer registers its ACME account on first use, and a cluster-wide fault such as a solver webhook whose APIService is missing holds *every* issuer at `Ready=False`. A not-Ready issuer is reused and reported in a notice, so you can check the webhook before students arrive. |
| **Present**, but HTTP-01 only | Treated as unusable: Let's Encrypt does not issue wildcard certificates over HTTP-01. |
| **Gone** | The issuer is still named, because there is nothing to build a replacement from — but the notice says so plainly, and names what you have to do: enter this lab's DNS credentials to get an issuer of its own, or create the named issuer on the cluster. Without one, every workspace certificate stays Pending. |
| **Unverifiable** — the cluster could not be read in time, or your credentials may not list ClusterIssuers | The other labs' records decide. A failed read is not evidence that the issuer is gone. |

!!! warning "ExternalDNS cannot be shared"
    Its namespace, credential secret and Helm release all have fixed names and are
    created even when DNS-01 is already configured, so a second lab with the
    [ExternalDNS](#externaldns-optional) strategy conflicts no matter how it is
    configured. Use the **Wildcard record** strategy for at least one of the two labs.
    EasyLab warns if it sees this combination.

#### DNS Provider (Optional)

Shown once you pick **Custom domain — automatic**. Select a DNS provider to automate A-record creation and unlock wildcard certificates (DNS-01 challenge):

| Provider | Setup required |
|----------|---------------|
| **OVH DNS** | OVH application key, secret, and consumer key with `/domain/zone/*` permissions |
| **Azure DNS** | Azure service principal with `DNS Zone Contributor` role on the DNS zone resource group |

!!! warning "DNS Zone is required"
    When you select a DNS provider you **must** fill in the **DNS Zone** field with the parent zone that hosts your domain — for example, domain `ai-bb.yodamad.fr` belongs to zone `yodamad.fr`. The domain must sit inside the zone. Leaving the zone empty (or entering a zone the domain is not part of) is rejected as soon as you submit the form, before any infrastructure is provisioned.

When a DNS provider is configured:

1. EasyLab automatically creates the A record `<domain> → <ingressIP>` during deployment.
2. The wildcard A record `*.<domain> → <ingressIP>` is created too, so every student workspace subdomain resolves without any manual DNS work.
3. cert-manager uses DNS-01 (instead of HTTP-01) to prove domain ownership, which supports wildcard certificates.
4. A single **wildcard certificate** for `*.<domain>` is issued into the workspace namespace, and every workspace ingress is served from it. No workspace requests a certificate of its own, so the Let's Encrypt weekly limit stops being a concern — and because the certificate already exists, workspaces are reachable over HTTPS as soon as their pod is ready, with no ACME wait.

##### ExternalDNS (Optional)

Some DNS administrators will not hand out a wildcard record. Once a DNS provider is
selected, a **DNS record strategy** choice appears below the credential fields —
**Wildcard record** (default) or **ExternalDNS**. Picking **ExternalDNS** installs
[ExternalDNS](https://kubernetes-sigs.github.io/external-dns/) into the cluster
instead: it watches the workspace ingresses and creates one DNS record per workspace,
removing each one when its workspace goes away.

Both supported DNS providers work with it — Azure DNS at ExternalDNS's *Stable* support
tier, OVHcloud at *Beta*. It reuses the same credentials you entered above, so there is
nothing extra to configure. Note that OVH needs the `POST /domain/zone/*/refresh` right
in addition to the `/domain/zone/*` record rights.

Trade-offs versus the wildcard record:

* Records appear roughly a minute after a workspace starts (ExternalDNS's sync interval, plus DNS TTL) rather than resolving instantly. The student portal already accounts for this — it withholds the **Open** button until the hostname actually resolves, so nobody clicks too early.
* It adds a component to the cluster and holds a copy of the DNS credentials in its own namespace.

The wildcard **certificate** is unaffected either way: it is issued through DNS-01 TXT
records written by cert-manager, independently of what creates the A records.

!!! note "OVH DNS credentials"
    The OVH credentials for DNS management may differ from your cloud project credentials. Create a separate OVH application at <https://www.ovh.com/auth/api/createApp> with access to the `/domain/zone/*` endpoints.

!!! note "Azure DNS credentials"
    Create a service principal (`az ad sp create-for-rbac`) and assign it the `DNS Zone Contributor` role on the resource group that contains your Azure DNS zone. Azure DNS uses cert-manager's native solver — no additional webhook is required. If you also enable ExternalDNS, the same service principal needs `Reader` on that resource group on top of `DNS Zone Contributor`.

    Fill in **all five fields** (tenant ID, subscription ID, resource group, client ID, client secret): EasyLab authenticates to Azure DNS with that service principal, and the server has no Azure CLI to fall back on. This also means the DNS zone can live in a different subscription than the lab cluster.

### Environment Variables

Each workspace template can define environment variables passed to the workspace
container. They live under **Setup on start** on the
[Templates step](#the-templates-step): click **+ Add Variable** and fill in a name
and a value.

![Environment variables](screens/variables.png)

### Cleaning Configuration (Step 7)

The last step of the wizard lets you configure automatic cleanup policies for both workspaces and the entire lab.

![Cleaning configuration step](screens/cleaning-config.png){width=700}

#### Workspace Lifetime

Set **Workspace Lifetime** (with a unit of Hours or Days) to automatically delete student workspaces after a given duration. The cleanup service checks at a regular interval (default 5 minutes, configurable via `CLEANUP_INTERVAL_MINUTES`) and deletes any workspace whose creation time exceeds the limit.

Leave the field at `0` or leave it empty to disable automatic workspace cleanup.

#### Pause Idle Workspaces

Set **Pause Idle Workspaces** to a number of minutes to stop paying for workspaces nobody is using — overnight on a multi-day workshop, or after students have left. Unlike the lifetime above, nothing is deleted: the workspace's pod is stopped so it no longer reserves CPU and memory, while its files, URL and password are kept. The student brings it back in one click (see [Paused workspaces](student.md#paused-workspaces)).

How "idle" is decided, and what protects a student who is working:

* A workspace counts as **in use for as long as its IDE is open in a browser**, even if the student is only reading and not typing. It only starts to count as idle once the tab is closed, or the laptop goes to sleep or loses its connection.
* It is paused only after being found idle for longer than the timeout on **two consecutive checks**. Idle checks run on their own short interval (default every minute, `IDLE_CHECK_INTERVAL_MINUTES`) — not on the slower workspace-cleanup interval — so expect the pause within a minute or two of the timeout.
* Whenever activity cannot be read — the cluster is unreachable, the workspace does not answer, or its image is not code-server — the workspace is **left running**.
* A workspace that is still starting, or that was created or resumed less than one timeout ago, is never paused. Neither is an [ephemeral](templates.md) workspace, whose files would not survive it.
* This setting **does not apply to [OpenChamber](templates.md#ai-labs-with-openchamber) workspaces** (`ide: openchamber`), whatever you set it to. OpenChamber publishes no activity signal, and browser activity would be the wrong one anyway: an agent keeps working with nobody watching, so a pause would interrupt real work. Bound those labs with the workspace lifetime above, or pause them by hand from the lab's workspace list.

The minimum is `10` minutes (a smaller value is raised to it). Choose something **longer than your breaks** — 60 to 90 minutes is a good default — because two things are lost when a workspace is paused: running processes and open terminals. In particular, a long-running command left in a terminal with **no browser attached** looks idle and will be stopped.

Leave the field at `0` or empty to never pause workspaces.

!!! tip "A workspace that is not pausing"
    Whenever an idle check leaves something running, the server logs one summary line per lab accounting for every workspace, for example:

    ```
    [idle] job lab-42 (60 min timeout), 12 workspace(s): paused 1, awaiting a second reading 2, stop failed 0, activity unreadable 0, activity not reported by the IDE 0, in use 8, within grace period 1, not running 0, no volume to keep 0
    ```

    `in use` is the usual answer, and almost always means an IDE tab is still open somewhere (see the first bullet above). `activity unreadable` means the workspace did not answer the check — the preceding `[idle] leaving workspace … alone:` line says why — and those are deliberately left running. You can read the same signal the check reads with:

    ```bash
    kubectl get --raw "/api/v1/namespaces/workshops/services/http:<workspace-name>:80/proxy/healthz"
    ```

    `{"status":"alive"}` means a connection to the IDE is still open, so the workspace counts as in use; `"expired"` reports the last activity timestamp the timeout is measured from.

    `activity not reported by the IDE` counts OpenChamber workspaces, which are never auto-paused (see the bullet above). Because that is a permanent property of the lab rather than something that changed, it is not on its own a reason to log the line — a lab whose templates are all OpenChamber simply logs nothing.

#### Close to New Students

Set a **Date** (and optionally a **Time**) for the lab to stop being offered to new students. From that moment the lab behaves exactly as if you had pressed **Close lab to new students**: students without a workspace no longer see it and cannot request one, while existing workspaces keep running and their owners keep access. Nothing is deleted. See [Close it on a schedule](admin-lab-management.md#close-it-on-a-schedule).

* If only a date is set, the lab closes at 23:59 that day (server local time).
* Leave the date empty for no scheduled close. The field is optional.
* A date that is not in the future is ignored at creation: the lab is created open, with no schedule, rather than born closed.
* This is independent of **Lab Deletion** below. Closing a lab does not destroy it.

#### Lab Deletion

Set a **Date** (and optionally a **Time**) for the entire lab to be automatically destroyed. When the scheduled date/time is reached, EasyLab runs `pulumi destroy` on the lab without any manual action.

* If only a date is set, the lab is destroyed at 23:59 that day.
* Leave the date empty to disable scheduled lab deletion.
* Like a manual destroy, this never removes the lab's Traefik or cert-manager
  installation — see [the note above](#https-configuration-optional) on why.

!!! note
    The cleanup service also runs scheduled lab deletion checks at the same interval as workspace cleanup. Set `CLEANUP_INTERVAL_MINUTES` to a lower value if you need finer-grained precision (default is 5 minutes).

!!! note "Recreating a lab that had a deletion date"
    When you **Recreate** a lab whose scheduled deletion date has already passed, EasyLab prompts you for a **new** deletion date before recreating. This prevents the recreated lab from being destroyed immediately by the cleanup service. Enter a future date, or leave it blank to keep the recreated lab running with no scheduled deletion.

## Deployment progress

After you click **Create Lab**, the wizard is replaced by the deployment progress panel, which shows the job status and the Pulumi output and refreshes every 10 seconds.

* When the lab reaches **completed**, a **Go to Lab Administration** button appears next to the status badge. It opens the lab detail page, where you manage workspaces, credentials, and lifecycle (see [Lab management](admin-lab-management.md)).
* If kubeconfig is available, a **Download Kubeconfig** button is also shown.
* If the deployment fails, EasyLab first **rolls back** whatever the deployment had already created, so a failed lab does not leave cloud resources running. The lab stays **running** while the rollback is in progress — you can follow it in the output — and only then turns **failed**, with a **Retry Job** button. See [Automatic rollback of a failed deployment](admin-lab-management.md#automatic-rollback-of-a-failed-deployment).

## Dry run (preview before create)

Before creating a lab, you can run a **dry run** to preview what Pulumi would do without actually provisioning resources. This is useful to validate configuration and catch errors early.

1. Complete the lab creation wizard up to the final step.
2. Click **Dry Run** instead of **Create Lab**. EasyLab runs `pulumi preview` and shows the planned changes.
3. If the dry run succeeds, the job appears in the labs list with status **dry-run-completed** (🔍).
4. From the labs list, you can then **Create Lab** on that job to perform the real deployment with the same configuration.

Dry-run jobs do not create any cloud or Kubernetes resources; only real runs do.
