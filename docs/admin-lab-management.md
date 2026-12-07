---
icon: lucide/list-checks
title: Manage Labs
---
# Managing Labs

This page covers everything you can do with a lab once it exists: the labs list,
the lab detail page, retrying or recreating a lab, adding templates, editing
lifecycle policies, and lab credentials. See [Creating a Lab](admin-lab-creation.md)
for the creation wizard itself.

## Manage your labs

Clicking on the `Labs` button in the header will redirect you to the labs list page. The **Provider** dropdown is available on every admin page and navigates directly to the OVH or Azure configuration page.

The page header also has a **Student Password** button, next to **New Lab**. Click it
to reveal the password students use to sign in to **this instance's own** student area,
with a **Copy** button alongside — handy if you're administering EasyLab without shell
or deployment access and don't want to track down whoever set that variable. It comes
from the [Student portals](student-portal.md#the-student-portals-page) page, or from the
`LAB_STUDENT_PASSWORD` environment variable when nothing is set there (see
[Docker configuration](docker.md)).

This is the password students type on `/student/login` on this instance. It is **not**
every lab's password: a lab running [its own student portal](#the-labs-student-portal-password)
has a separate one of its own. And it has nothing to do with an individual student's
workspace (code-server) password, which is personal to that student and generated
per-workspace — EasyLab never exposes a student's workspace password through the admin
UI. If no password is set anywhere, the dialog says so: password sign-in is disabled
here, and students can only sign in via Azure AD, GitHub or GitLab if configured
(see [Azure AD authentication](azure-ad.md)).

![Student Portal Login dialog](screens/student-password.png){width=450}

![Lab Info](screens/lab-info.png){width=850}

The table shows, per lab:

* **Status** — created, running, completed, failed, destroyed, or dry-run-completed (preview-only)
* **Name** — the stack name and description you gave it when creating it, with a dashed
  **Closed** badge when the lab is [closed to new students](#close-a-lab-or-a-template-to-new-students)
* **Creation date**
* **Cleanup** — the workspace lifetime policy (*i.e. after how many hours/days the workspaces will be deleted*)
* **Deletes at** — the lab's scheduled auto-destroy date, if one is set

The list is paginated at 25 labs per page once you have more than that; use the **Previous**/**Next** buttons at the bottom of the table to navigate.

Every row's **Actions** column has a single **Manage** button that opens the lab's own
[detail page](#the-lab-detail-page) — everything you can do with a lab lives there now.
The one exception is a status-contextual quick action next to **Manage**: a **Retry**
button on a failed lab, or a **Recreate** button on a destroyed one, so you can act on
several labs from the list without opening each one individually. Both open the same
[retry/recreate choice](#retry-or-recreate-a-lab) the detail page's Danger Zone offers.

### The lab detail page

Clicking **Manage** on any lab opens `/labs/{id}` — one page with everything about that
lab, organized into tabs at the top:

![Lab detail page](screens/lab-detail.png){width=850}

* **Overview** — provider, cluster, node pool, domain, DNS provider, and configured
  workspace templates at a glance; the **Download Kubeconfig** and **Export Templates
  YAML** actions; and, once the lab is completed, an inline **Lab Endpoint Info** panel
  with the workspace base URL and namespace (this replaces the old read-only modal).
  Once the lab is completed it also shows the lab's [student portal](#student-portal).
  A small **lifecycle strip** under the page header plots the lab's timeline — created,
  deployed, each automatic cleanup sweep, and its scheduled or actual destruction — using
  the same data as the Lifecycle & Cleanup section below.
* **Progress** — shown only while a lab is pending, running, failed, or a completed dry
  run; this is the same live-updating deployment log the creation wizard shows, embedded
  here instead of on a separate page. The panel refreshes every 10 seconds while the
  deployment is in flight and follows the newest log lines, unless you scroll up — then
  it stays where you left it so you can read. When a deployment you are watching
  finishes, the page reloads itself so the **Workspaces & Templates** tab appears.
* **Workspaces & Templates** — shown once the lab is completed; this absorbs everything
  that used to live on the standalone **View Workspaces** page: the **Credentials**
  panel, the **Templates on this lab** panel (with **Bake image**/**Rebuild** and
  **Remove**), the **Add Template** drawer, and the **Active Workspaces**/**History** tabs. See
  [Templates on a lab](#templates-on-a-lab) and the sections after it below — the
  content is unchanged, only where you reach it moved.
* **Feedback** — a compact summary (average rating, most recent comments) with a link to
  the full [feedback page](feedbacks.md) for this lab.
* **Notify** — send a message to this lab's students mid-workshop and see what is
  currently showing. See [Notify students](#notify-students).
* **Lifecycle & Cleanup** — an inline form for the workspace lifetime, the idle
  timeout after which unused workspaces are paused, the date/time the lab closes to new students, and the lab deletion date/time (this replaces the old **Edit Lifecycle** modal), plus a history table of
  every automatic cleanup sweep that has run.
* **Activity** — this lab's entries from the [audit log](audit-log.md), filtered to just
  this lab.
* **Danger Zone** — **Retry**, **Recreate**, **Destroy Stack**, and **Remove Lab**,
  status-gated the same way they always were, now grouped together and visually set
  apart rather than mixed in with everything else.

The old `/labs/{id}/workspaces` URL still works — it redirects into this page's
Workspaces & Templates section.

### Notify students

The **Notify** tab sends a message to the lab's students while the workshop is running —
"back in 10 minutes", "move on to exercise 3", "I am about to restart the cluster".

![Notify students](screens/lab-notify.png){width=850}

Fill in the form and press **Send message**:

* **Message** — up to 500 characters. Anything longer is cut.
* **Send to** — **All students of this lab**, or one student picked from the list. The
  list holds the students with a workspace in this lab right now, so it empties as the
  workshop winds down and workspaces are cleaned up. A paused workspace still counts. A
  student who has signed in but not yet asked for a workspace cannot be picked
  individually, though a lab-wide message still reaches them once they have one. If the
  lab's cluster cannot be reached, the list falls back to everyone who has ever had a
  workspace here, so that a blip does not leave you unable to address anybody.
* **Level** — **Info** or **Warning**. A warning is shown in amber, and in the IDE as a
  warning rather than an information message.
* **Stays up for** — 5, 15 or 30 minutes, or an hour. This is the whole of the message's
  lifetime: it disappears on its own when the time is up, and students have nothing to
  dismiss.

**Currently showing** lists what is live, who it went to and how long it has left, with a
**Take down** button to end one early.

#### Where the message turns up

A student sees the same message in two places, so it reaches them whether or not they are
looking at the portal:

* **As a desktop notification**, raised by the student portal from whatever tab it is open
  in — so it pops up over the IDE they are working in. This needs the student to have
  pressed the bell in the portal header once and allowed notifications, and a portal tab
  to still be open somewhere. See [the student's side](student.md#messages-from-your-admin).
* **Inside their IDE**, without any permission to grant. The message pops up in
  code-server naming you as the sender, and a megaphone stays in the student's status bar
  for as long as it is up; from there they can open a **Workshop messages** panel listing
  everything still live with the time each has left. Messages clear themselves, so there is
  nothing for a student to dismiss — see [the student's side](student.md#messages-from-your-admin).
  A workspace created before the lab had a notification address is not left behind:
  EasyLab points it at the lab's address on its own, on the same background pass that
  cleans up workspaces (every 5 minutes by default), and that **restarts the student's
  IDE pod once**. A workspace that already has the right address is left alone, so this
  happens once per workspace and never again. The student's own request for that
  workspace does the same thing immediately, if you would rather not wait for the pass.

  It needs an address that a pod in the
  lab's cluster can actually reach: the lab's own [student portal](student-portal.md), or
  this instance's [public address](student-portal.md#the-student-portals-page). A loopback
  address such as `http://localhost:8081` is ignored, because inside a workspace it would
  point back at the workspace itself — so on a purely local instance, students get the
  messages on the portal pages only, not inside code-server. If the lab uses its own
  portal, that portal must run an EasyLab image built from the **same version** as this
  instance: an older portal image has no notification endpoints, and the messages silently
  never arrive. Without a usable address, the desktop notification and the portal page
  remain the channels.

A student with no EasyLab tab open and no running workspace sees the message the next time
they load a portal page, as long as it has not expired.

!!! warning "Messages are not private"
    A message is copied into the lab's own cluster so the lab's portal and workspaces can
    read it. Never send a password, a token or anything else confidential this way — use
    the lab's [credentials](#lab-credentials-private-registries-and-repositories) for that.

Every send and take-down is recorded in the [audit log](audit-log.md) as `lab.notify` and
`lab.notify_cancel`. The message text itself is not logged.

### Student portal

A completed lab's **Overview** tab has a **Student portal** strip. It manages the
[in-lab student portal](student-portal.md): a student space dedicated to this lab,
running in the lab's own cluster.

![Student portal on the lab detail page](screens/lab-student-portal.png){width=850}

* **No dedicated student portal** — the lab's students use the central student space.
  Click **Deploy student portal** to give the lab its own. The button waits for the
  deployment and reports its outcome.
* **Student portal · running** (or **starting**) — the strip shows the portal's address,
  which is the one to give this lab's students. **Redeploy** runs the deployment again
  (for instance after fixing what made it fail); **Remove portal** deletes it from the
  cluster and sends the lab's students back to the central student space. Whatever the
  portal still had to report — workspaces created, feedback — is collected first.

If the deployment failed, the reason is shown under the strip (**Student Portal Not
Deployed**), and EasyLab retries on its own every few minutes. The strip also tells you
when the portal can only offer password sign-in because this instance's public address
is not set, with a link to the [Student portals](student-portal.md#the-student-portals-page)
page where you set it.

You never have to push changes to the portal: closing a template, adding one, editing the
lifecycle and so on reach it within seconds, and what students do there shows up in this
page's Workspaces, Feedback and Activity tabs.

#### The lab's student portal password

Every portal has **its own** student password, so the password you give one lab's students
opens that lab and no other. EasyLab generates one — short and in groups, meant to be read
out to a room — the first time the portal is deployed.

Click **Student password** in the strip to see it, with a **Copy** button alongside.

![The lab portal's password dialog](screens/lab-portal-password.png){width=700}

In the same dialog you can:

* **Set your own** — type a password of at least 8 characters and click **Save**, for
  something easier to dictate or print on a handout.
* **Generate a new one** — replaces it with a fresh generated password.

Either way the new password reaches the lab's portal within seconds. Changing it signs
nobody out: students already working keep their session, but the next one to sign in needs
the new password — so rotate between sessions rather than in the middle of one.

!!! warning "The central student space has its own password, and it reaches every lab"
    The password above protects this lab's portal. The student space on this admin
    instance has a separate password (the **Student password** button on the Labs page)
    and it lists *every* lab, so that one does reach all of them. If a lab should be
    reachable only through its own portal, run the admin instance with `-mode=admin` —
    it then serves no student space at all. See
    [In-lab student portal](student-portal.md#run-modes).

!!! info "A password is not an identity"
    A portal password says the person belongs in that lab, not *who* they are: students
    type their own email address on the sign-in form and it is not verified. Use
    Microsoft, GitHub or GitLab sign-in where it matters who did what.

### Retry or recreate a lab

Clicking **Retry** on a failed lab, or **Recreate** on a destroyed one — from the list's
quick-action button or from the detail page's Danger Zone — first asks you to
choose between two options:

![Retry or recreate choice](screens/retry-recreate-choice.png){width=450}

* **Rerun as-is** — behaves exactly as before: the lab is retried/recreated with the
  configuration it already has, without opening the wizard. For **Recreate**, this still
  prompts for any credentials the lab's templates reference and, if the lab's scheduled
  [deletion date](admin-lab-creation.md#lab-deletion) has already passed, a new date.
* **Edit configuration first** — opens the full lab creation wizard, pre-filled with the
  lab's current settings (network, compute, DNS/HTTPS, workspace templates, lifecycle),
  so you can fix a value — a wrong region, an unavailable flavor, a stale domain — before
  resubmitting.

A few things to know when editing before a retry or recreate:

* **Secrets are never pre-filled.** Provider API credentials, DNS credentials, and a
  BYO-Kubernetes kubeconfig are stripped from the lab's stored configuration before it
  reaches the wizard, the same way they already are everywhere else EasyLab exposes a
  lab's config. Leaving these fields blank when editing a **retry** keeps the lab's
  existing values; leaving them blank when editing a **recreate** means none — you must
  re-enter them there, the same as with **Rerun as-is**.
* **The lab name (stack name) cannot be changed when editing before a retry.** A retry
  redeploys the same lab under the same Pulumi stack name, so the field is read-only in
  that mode. It stays editable when editing before a recreate, since recreating always
  provisions a new stack.
* **Editing before a retry keeps the same lab.** Submitting applies your changes to the
  same failed lab and reruns it — it does not appear as a new entry in the labs list.
  **Editing before a recreate**, like **Rerun as-is**, always creates a new lab entry; the
  destroyed one stays in the list for history.
* Avoid switching a lab between **Create New Infrastructure** and **Use Existing
  Cluster** when editing before a **retry** of a lab whose
  [rollback failed](#automatic-rollback-of-a-failed-deployment), and which therefore
  still holds real cloud resources — Pulumi would treat the switch as those resources no
  longer being wanted and destroy them. This is safe to change freely after a successful
  rollback, and when editing before a **recreate**, since both start from a fresh stack.

### Automatic rollback of a failed deployment

When a deployment fails — on a first creation, a recreate, or a retry — EasyLab
immediately destroys whatever that deployment had already created (network, gateway,
Kubernetes cluster, node pool, Helm releases, DNS records…), so a failed lab does not
leave orphan resources running and billing. There is nothing to enable.

* The lab stays **running** during the rollback and its output shows the destroy; it
  turns **failed** once the rollback is over. **Retry** and **Destroy Stack** are only
  offered from that point.
* After a successful rollback (`✅ Rollback completed` in the output) nothing is left
  of the attempt, so a **Retry** redeploys the lab from scratch rather than resuming
  where it failed. The kubeconfig of the removed cluster is no longer offered for
  download.
* On a **Use Existing Cluster** lab, cert-manager, Traefik, the ClusterIssuer and the
  DNS-01 setup are left in place, exactly as when destroying such a
  lab: other labs on the same cluster may rely on them. A workspace namespace another
  lab is using is preserved on the same terms — a failed deployment must not be able
  to roll back over a lab that is already running in that namespace.
* If the rollback itself fails, the lab's error says so (`automatic rollback failed`),
  the stack state is kept, and the kubeconfig stays available when the cluster exists so
  you can inspect it. Resources may then still exist: fix the cause and **Retry**, or
  use **Destroy Stack** to remove them.

!!! note "What a rollback cannot remove"
    A resource whose creation was interrupted before the cloud provider confirmed it is
    not known to Pulumi, so the rollback cannot delete it. This is rare — Pulumi warns
    about a pending operation in the output when it happens — and is worth a check in
    your provider's console.

### Templates on a lab

The lab detail page's **Workspaces & Templates** section shows a **Templates on this
lab** panel above the workspace list. It lists every template configured on the lab, with its IDE and
image (or `devcontainer` when the workspace is built from a devcontainer), and a
badge telling you which templates currently have running student workspaces:

* **● N running** — N live workspaces were created from that template.
* **none** — the template is configured but no student has an active workspace
  from it yet.

Use the **Refresh** button to update the counts as students start and stop
workspaces.

A template that is [closed to new students](#close-a-lab-or-a-template-to-new-students)
has a dashed border and a **Closed to new students** badge. Its running count stays
as it was, because closing a template leaves its workspaces alone. The panel header
counts them too, for example "3 configured, 1 closed".

A template that is still a **draft** carries a **Draft** badge and a note saying no
student can see it yet, and the panel header counts those as well ("3 configured, 1
draft"). See [Trial a template before students see it](#trial-a-template-before-students-see-it).

> Attribution applies to workspaces **created after this feature shipped**. Any
> workspace that was already running beforehand has no template recorded and is
> reported as a small "not attributed to a template" note; it is attributed once
> the workspace is recreated. Because workspaces are cleaned up on their lifetime,
> this resolves on its own.

### Image pre-pull

Each lab keeps its workspace images cached on the cluster's nodes, so a student
never waits for an image download that could have happened earlier. EasyLab runs
one DaemonSet per lab, `easylab-prepull-<lab id>`, in the workspace namespace.
Its pod pulls every image the lab's templates use (IDE image, sidecars,
git-clone helper, and baked or envbuilder images), then idles on a `pause`
container. It requests almost no CPU or memory.

* It is created when the lab finishes provisioning, and updated right away when
  you add a template or a bake succeeds. The background cleanup pass (every 5
  minutes) also re-checks it, which covers templates edited any other way and
  nodes the autoscaler adds.
* If every template sets the same **Node Selector**, pulls are limited to those
  nodes. Otherwise every node pulls — except the pool the EasyLab server itself is
  pinned to, if any: with the Helm chart's `nodeSelector` set (see
  [Pinning to a dedicated node pool](helm.md#pinning-to-a-dedicated-node-pool)),
  nodes carrying those labels are left out, since the server runs there and student
  workspaces do not. A template **Node Selector** takes precedence: when pulls are
  already pinned, nothing is excluded on top of it.
* It uses the templates' `image_pull_secrets`, plus the in-cluster registry's
  credentials when a baked image lives there.
* Destroying the lab removes it, including on a bring-your-own cluster.

To check it, run `kubectl get ds -n <workspace namespace>`. It should show one
ready pod per node.

### Pre-baking a devcontainer template

A devcontainer template's card carries a **Bake image** button (**Rebuild** once a
bake has already succeeded); a plain (non-devcontainer) template shows neither:

![Bake image and Rebuild buttons on devcontainer template cards](screens/template-bake.png){width=700}

Baking builds the devcontainer **once**, pushes the result as a normal image, and
records it on the lab — every student workspace for that template then does an
ordinary image pull instead of running the build itself.
This skips both the build *and* the per-pod layer extraction described in
[A warm cache skips the build, not the extraction](templates.md#devcontainer-workshops), which is the larger cost even with a warm `cache_repo`.

The template's **git repository** is baked into the image too. A student's
workspace copies it onto their volume on first start rather than cloning it, so
starting a workspace no longer depends on the git host at all. Private
repositories included: the bake clones with the template's git credential, and
the token never ends up in the image. See
[Pre-baking: skipping the build entirely](templates.md#pre-baking-skipping-the-build-entirely).

Clicking the button starts a background build and shows a **building** badge that
updates on its own; it turns into a **baked _(date)_** badge once done, or shows the
failure if it did not succeed. Building runs as a one-off job in the lab's cluster,
entirely separate from any student's workspace — no one waits on it.

A template that uses the in-cluster registry has one more step in front of the build:
on a lab's first bake that registry is created from scratch, and its storage and pod
take a minute or so to come up on a new cluster. EasyLab waits for it to actually
serve before starting the build, so the **building** badge can sit there a short while
before anything is being built — pushing into a registry that is still starting would
otherwise produce an image with nothing in it. A registry that never comes up (no
default storage class, an unschedulable pod) ends the bake as **failed** with that
reason, rather than after the full build timeout.

#### Baking automatically

You do not have to click **Bake image** yourself. **Bake devcontainer images
automatically** is offered in two places:

* **When creating a lab** — on the wizard's
  [Workspace step](admin-lab-creation.md#baking-devcontainer-images-automatically).
  Every devcontainer template of the lab is baked as soon as its cluster is up, so the
  images are usually ready by the time students arrive. The lab is reported ready
  without waiting for the bakes: they keep running in the background, and each
  template's card shows its **building** badge until its own is done.
* **When adding a template** — at the bottom of the
  [Add Template drawer](#add-a-template-to-an-existing-lab), for the template being
  added. It opens on the lab's own setting.

An automatic bake is the same bake as a click on the button, with the same
requirements: a cache registry, and a domain when that registry is hosted
in-cluster. One that cannot start, or that fails, does not fail the lab or the
template addition — the template's card shows the **failed** badge and the reason,
and **Rebuild** retries it. Until a bake succeeds, students of that template simply
build the devcontainer in their own workspace, as they would with no bake at all.

Automatic bakes appear in the [audit log](audit-log.md) as `lab.template_bake` with
`(automatic)` after the template name — attributed to `system` for a lab's creation,
and to the admin who added the template otherwise.

A **failed** badge covers two different things, both worth knowing apart: the build
itself can fail (a bad devcontainer.json, an unreachable base image), or the build
can succeed and push fine but the image never becomes *pullable* — EasyLab confirms
the image is actually fetchable, over the same trusted connection a student's pod
would use, before ever showing **baked**. The second case almost always means an
in-cluster registry whose TLS certificate hasn't finished issuing (or never will,
if the lab's cert-manager `ClusterIssuer` doesn't exist) — see the troubleshooting
table in [Devcontainer workshops](templates.md#devcontainer-workshops) for what to
check. **Rebuild** retries the whole thing once the underlying issue is fixed.

!!! warning "Baking to the in-cluster registry needs a domain"
    A template using **Host in-cluster** for its cache registry can only be baked
    once the lab has a domain configured. The build itself doesn't need one — the
    reason is what happens *after*: a student's workspace pulls the baked image the
    same way it pulls any other image, which requires a registry the cluster
    trusts. The in-cluster registry gets that trust from the lab's own domain
    certificate; without a domain there is nothing to issue one from, and baking is
    rejected with an explanation. A template with an **external** cache registry
    has no such requirement — that registry is already trusted independently of
    this lab.

!!! tip "A bake does not track the repository"
    Baking is a point-in-time snapshot of both the devcontainer and the repository's
    content: it is not re-triggered automatically when new commits land, including a
    `devcontainer.json` change. Click **Rebuild** whenever the source changes and you
    want students to get the update — until then, new workspaces keep getting the
    previously baked content. Workspaces already started are never touched either
    way.

!!! note "Upgrading from a version without repository baking"
    - A template baked before this version keeps cloning its repository at workspace
      start until you click **Rebuild** once.
    - The in-cluster registry now requires authentication. EasyLab turns it on — and
      restarts the registry, a few seconds' interruption — the next time a bake or a
      workspace uses it; there is nothing to configure. A baked workspace created
      **before** that point has no credentials for it: it keeps working, but if its
      pod is ever moved to a node that has not cached the image, the pull fails with
      `401 Unauthorized`. Delete and recreate that workspace.

### Workspace history

The workspace list sits behind an **Active Workspaces** / **History** pair of tabs
(each labelled with a live count) — separating the current cluster state from the
lab's full activity log keeps either one from crowding out the other. The
**Refresh** button applies to whichever tab you're on and sits with the tabs
rather than inside either one.

**History** records every workspace **created** and **deleted** for the lab,
newest first — who owned it, which template it came from, and when. Unlike
**Active Workspaces**, this is not a live view of the cluster: a workspace still
shows up here after it has been deleted (by a student, by you, by
[removing its template](#remove-a-template-from-a-lab), or by automatic lifetime
cleanup), which is what lets you see who held a workspace once it is gone.

Each entry shows:

* A green **+** badge for a creation, or a red **−** badge for a deletion
* The workspace name and owner's **email** (falls back to the sanitized workspace
  username for workspaces created before email tracking was added)
* The template it was created from (blank for workspaces created before template
  attribution was added)
* The date and time of the event

The **Active Workspaces** tab's Owner column follows the same rule: email when
known, the sanitized username otherwise.

The history is stored with the lab and survives a server restart; it is cleared
when the lab itself is deleted.

Use **Export CSV**, above the history list, to download the full history as a
`workspace-history-<lab>.csv` file — handy for record-keeping or sharing usage
with someone who doesn't have admin access. The export always contains the whole
history, whatever filters are set on the list.

### Filter and page through workspaces

Both tabs have a filter bar above the list and a pager below it, so a lab with a
full room of students stays readable:

![Filters and pager on the Active Workspaces tab](screens/workspaces-filters.png){width=850}

* **Search** — matches any part of the workspace name or its owner, ignoring case.
* **Status** (Active Workspaces) — lists only the statuses workspaces currently have.
* **Action** (History) — **Created** or **Deleted**.
* **Template** — one of the lab's templates. Workspaces from before template
  attribution have no template and only show under **All templates**.

Filters combine, and changing one returns to the first page. The pager shows which
entries are on screen (*1–10 of 13 (filtered from 63)*), **Previous**/**Next**, and a
page size of 10, 25 (the default), 50 or 100. The counts on the tabs stay the lab's
totals. Filters and the page are not kept across a reload or **Refresh**.

Selection follows what is on screen: the header checkbox selects the rows of the
current page, and a selected workspace is unselected as soon as a filter or a page
change hides it. **Delete Selected** therefore never deletes a workspace you can't
see — to bulk-delete more than one page, raise the page size first.

### Add a template to an existing lab

The **Workspaces & Templates** section of a completed lab's detail page has an **Add
Template** button that opens a side drawer for appending a workspace template without
recreating the lab.

The drawer *is* the wizard's [**Workspace Templates**
step](admin-lab-creation.md#configure-workspaces) — the same editor, rendered from the
same source — so every option available when creating a lab is available here, and the
three ways to define a workspace are the same, in the same order. The drawer opens
on **From a devcontainer**; click **Build with a form** for the form builder:

![Add Template drawer](screens/add-template-drawer.png){width=480}

* **From a devcontainer** — name and describe the template, then point at a workshop
  repository (or upload a `devcontainer.json` / repository `.zip`). The devcontainer
  can live in the workshop repository or in a separate, shared config repository; the
  build cache can be an external registry or one EasyLab hosts in the cluster; and
  resource overrides sit under the importer's own **Advanced options**. EasyLab reads the devcontainer,
  generates the template YAML, and opens it for review before you add it. The name is
  required here too, so an import cannot silently reuse the name of a template already
  on the lab.
* **Build with a form** — the same **Start from** cards, the same **What students
  will get** summary, and the same three visible decisions (name, editor, exercises
  repository), with the rest in the **Size & storage**, **Setup on start**, **Image
  & private access**, **Extras** and **Placement** groups. The credential pickers
  list the lab's real credentials rather than ones being defined, since this lab
  already has a cluster.
* **Paste YAML** — write (or **Validate**, or **Insert skeleton**, or **Upload file**)
  the template YAML directly. The document may define more than one template, and all
  are appended.

The drawer's context bar names the lab and lists the templates it already has, so a
duplicate name is visible before you submit (a clash is rejected). On success a toast
confirms the addition and the list refreshes.

Credentials work the same way as in the wizard, with one difference: the pickers offer
the credentials **this lab already has** (see [Lab credentials](#lab-credentials-private-registries-and-repositories)
below). Add one in the **Credentials** panel just above and it appears in the drawer's
pickers straight away — you do not have to recreate the lab to introduce a new token.
As in the wizard, a git-credential picker left on **Auto** uses the lab's git credential
when it has exactly one, for both the bake and the students' workspaces; with several,
pick one explicitly.
When a private repository's credential is picked, EasyLab reads it from the lab's
cluster to clone the devcontainer during the import, so there is no token to retype.
Only a credential that appears in this lab's own pickers can be read that way, and
the repository has to be an `http(s)` URL on a public host — that clone is made by
EasyLab itself and carries the token, so it is deliberately not allowed to reach a
private address (see [Importing a devcontainer](templates.md#importing-a-devcontainer)).

At the bottom of the drawer, **Bake devcontainer images automatically** starts the
bake of a devcontainer template as soon as it is added — the toast says so, and the
new template's card opens on a **building** badge. The box opens checked when the lab
was created with the option on (see [Baking automatically](#baking-automatically)),
and can be changed for each addition. It has no effect on a plain (non-devcontainer)
template, which has nothing to bake.

> Left unchecked, a devcontainer template added here still needs baking before students
> use it — see [Pre-baking a devcontainer template](#pre-baking-a-devcontainer-template)
> above. The **Bake image** button appears on the new template's card once it is added.

### Promote a template to another lab

Once a template works on one lab — a test lab, say, or last edition's — **Promote**
copies it straight to another lab, without the export, download and upload round
trip. The target can be a lab that is already up, or a lab that does not exist yet:
when a workshop moves to a new edition, the lab it will run on usually has not been
created.

Each card in the **Templates on this lab** panel has a **Promote** button. It is always
shown, including when this is the only lab you have. It opens a panel inside the card.

![Promote panel](screens/promote-panel.png){width=700}

#### To a lab that is already up

The panel offers:

* **Target lab** — any other lab that is up.
* **Name on the target lab** — filled in with the template's current name. Change it
  to promote the template under another name.
* **Bake its image on the target lab** — shown for a devcontainer template, and
  checked by default. See below.

Click **Promote**. The panel reports the outcome and links to the target lab, where
the template now appears like any other. **Close** closes the panel. The template
stays on this lab, unchanged: promoting copies, it does not move.

Only the template's definition is promoted:

* **A name the target lab already uses is refused**, never overwritten. Promote under
  another name instead; the target's own template is left as it was. To replace it,
  promote under a new name, then [close](#close-a-lab-or-a-template-to-new-students)
  or [remove](#remove-a-template-from-a-lab) the old one once students have moved.
* **Credentials are not copied.** They live in each lab's cluster (see
  [Lab credentials](#lab-credentials-private-registries-and-repositories)). If the
  template names a credential the target lab does not have, the panel lists it: add
  it in the target lab's **Credentials** panel, under the same name, before students
  request a workspace. When the target's cluster cannot be reached, the panel lists
  every credential the template names so you can check them yourself.
* **A baked image is not copied**, because it is built for one lab. With **Bake its
  image on the target lab** checked, the bake starts on the target as soon as the
  template is promoted and its card there opens on a **building** badge. Unchecked,
  use **Bake image** on the target lab when you are ready — see
  [Pre-baking a devcontainer template](#pre-baking-a-devcontainer-template).
* **The copy arrives open to students**, even if the template is closed to new
  students on this lab.
* **A draft stays a draft.** Unlike closing, being a
  [draft](#trial-a-template-before-students-see-it) is part of the template's own
  definition, so a draft promoted into another lab arrives hidden there too — it
  has not been validated on *that* lab's cluster. Trial it there and publish it
  when it works; publishing the copy does not publish the original.
* The two templates are independent from then on. Changing or removing one does not
  affect the other.

#### To a new lab

When the target lab does not exist yet, the panel's footer reads **Target lab not
created yet?** with a **Promote to a new lab** button. When no other lab is up, that
is the only thing the panel offers: it says so and proposes to promote the template
into a **new** lab instead, with a **Close** button beside it.

The button opens a single compact page (`/admin/promote`), not the seven-step
[New Lab wizard](admin-lab-creation.md). You say which cluster and which URL; EasyLab
creates the lab with this template on it. Nothing is deployed until you press
**Create lab**.

![Promote to a new lab](screens/promote-new-lab.png){width=700}

The page has these sections, in order:

1. **What is being promoted** — a read-only summary of the template (name, image, git
   repository, IDE, devcontainer if any) and the status of the source lab, with a link
   back to it.
2. **Credentials** — shown only when the template references credentials (a git
   credential, image pull secrets, or a devcontainer registry credential). It lists
   their names. Credentials live in each lab's own cluster and never travel with a
   template, so add them under the same name in the new lab's **Credentials** panel
   once it is up; workspaces that need them fail until then. The page deliberately
   does not collect them: the new lab has no cluster yet to hold them.
3. **The template definition that travels** — collapsed by default; it holds the
   template YAML in an editable box. Editing it changes the copy only, for example to
   bump an image tag between editions. The source lab's template is untouched either
   way.
4. **Which cluster** — pick a saved cluster (from the
   [Clusters](admin.md#cluster-profiles) page), upload a kubeconfig file, or paste one.
   If you give more than one, an uploaded file wins over pasted content, which wins over
   the saved cluster. When credential storage is locked, the saved clusters are not
   available and the page links to **Clusters** to unlock them.
5. **Which URL**:
    * **New lab name** (required) — prefilled with a free name derived from the source
      lab's, for example `devoxx-2025` becomes `devoxx-2025-2`.
    * **Domain** — leave blank to hand out `nip.io` URLs built from the ingress IP,
      with no certificate of your own.
    * **Let's Encrypt email** — prefilled from the source lab.
    * **Saved DNS profile** — prefilled with the source lab's profile when it still
      exists. The other choice is **No DNS provider — I manage the records myself**.
    * **DNS zone** — prefilled from the source lab; blank uses the profile's own zone.

    There are no DNS credential fields on this page. A [saved DNS profile](admin.md#dns-profiles)
    carries the provider and its credentials and EasyLab reads them from the vault when
    it creates the lab, so nothing secret is typed or rendered here. Manage profiles on
    the **DNS** page.
6. **What is already on that cluster** — the **Detect from cluster** button, below.
7. **Carried over from the source lab** — workspace namespace, workspace lifetime
   (hours), idle-pause minutes, **Give this lab its own student portal** and **Bake
   devcontainer images as soon as the cluster is up**. All are prefilled from the source
   lab and editable.
8. **Create lab**, **Dry run** or **Cancel**. **Dry run** previews first and then offers
   **Launch Real Deployment**, exactly as the wizard does.

##### Detect from cluster on this page

This is the same read-only scan as the wizard's
[**Detect from cluster**](admin-lab-creation.md#detect-from-cluster) (ingress
controller, external address, cert-manager, ClusterIssuer, default StorageClass, node
labels, workspace namespace, permissions), shown as the same findings list — the
[readout pictured there](admin-lab-creation.md#detect-from-cluster) is what you get here
too. Nothing on the cluster is changed. Two things differ:

* **There is no separate Apply step.** Whatever is found is applied to the lab's hidden
  settings as soon as the scan returns, because this page has no visible fields for them
  to overwrite.
* **The workspace namespace is reported, not overwritten.** The value in **Carried over**
  stays as you left it; if the namespace is taken, the findings say so.

Until a scan runs, or if it fails, the lab is created as if the cluster were empty:
EasyLab installs its own ingress controller and cert-manager. When a scan succeeds,
reuse is deliberately conservative:

* A ClusterIssuer is adopted only when it is Ready and has a DNS-01 solver, cert-manager
  is being reused, **and** a DNS profile is selected. Without a DNS profile there is
  nothing to give it the credentials it needs.
* A check that was refused (**couldn't check**) never turns into "reuse". Not being
  allowed to look is not the same as nothing being there.
* If the cluster's default StorageClass is node-local, the findings say so; set
  `storage_class` on the template (see [Persistence](templates.md#persistence)) so a
  rescheduled workspace does not come back empty.

##### What travels and what does not

| Travels | Does not travel |
|---|---|
| The one template's definition | The cluster, kubeconfig or saved-cluster choice |
| Workspace namespace | The domain and wildcard domain |
| Workspace lifetime | DNS credential **values** — only the profile selection travels, and the server resolves it from the vault |
| Idle timeout | The baked image, which is built for one lab |
| Student portal flag (only when this build ships a portal image) | The closed-to-students state |
| Auto-bake | Any scheduled close or deletion date |
| The DNS profile selection and DNS zone, as defaults | |
| The Let's Encrypt email, as a default | |

Scheduled dates are left behind because the source lab's has usually already passed,
and a close date in the past is rejected outright. Set new ones on the new lab from its
**Lifecycle & Cleanup** section.

If the new lab lands on a cluster that already hosts another EasyLab lab, the normal
shared-cluster handling applies and the response reports what it changed: the lab is
moved to a free workspace namespace, and the ingress controller, cert-manager and DNS-01
plumbing already there are reused rather than installed a second time.

The source lab is only read, never changed. A failed or destroyed source lab can still
be promoted from through a direct link, although the **Promote** button on the lab
detail page needs the source lab's cluster to be reachable to render at all.

This page is a shortcut for the common case, so it does not do everything the wizard
does. Use the full [New Lab wizard](admin-lab-creation.md) when you need any of:

* **A new cluster.** The page works with an existing cluster only; it cannot provision
  one.
* **Traefik or cert-manager node selectors.**
* **Credentials entered up front.** Add them to the new lab afterwards, as above.
* **A different name for the template.** The template keeps its name on the way; only
  the panel for a lab that is already up can rename it.
* **DNS credentials typed in directly.** The page takes a saved DNS profile and nothing
  else, so a one-off set of credentials has to be saved as a profile first — or the
  wizard used instead.

Any saved DNS profile can be picked, whatever provider the source lab used. Note that
**DNS zone** is prefilled from the source lab, so change it when the new domain sits in
a different zone: a domain outside its zone is refused when you press **Create lab**.

The [audit log](audit-log.md) records the promotion on the target lab as
`lab.template_promote`, with the template's name and the lab it came from. For a new
lab it sits beside that lab's `lab.create`, with the detail `<template> from lab
<source-lab-id>`. **Detect from cluster** on the promote page records `cluster.detect`,
as in the wizard, and a dry run records `lab.dry_run` plus `lab.template_promote`.

### Trial a template before students see it

A template is only really finished once a workspace has started from it: the image
pulls, the repo clones, the startup script succeeds. A **draft** template lets you
check that on the lab's real cluster with no student able to see it.

Mark one as a draft when you create it — the **Draft** checkbox in the wizard's
[Templates step](admin-lab-creation.md#the-three-visible-decisions) and in the
[Add Template drawer](#add-a-template-to-an-existing-lab) — or in YAML with
[`draft: true`](templates.md#hiding-a-template-until-it-works).

Each card in the **Templates on this lab** panel then offers:

* **Try it** — starts a workspace on that template, owned by you. It is an ordinary
  workspace: it appears in the lab's workspace list with the usual **Open** and
  **Delete** actions, and the lab's
  [workspace lifetime](admin-lab-creation.md#workspace-lifetime) and
  [idle pause](admin-lab-creation.md#pause-idle-workspaces) apply to it like any
  other. Clicking **Try it** again reopens the same workspace, and brings it back if
  it had been paused for inactivity. It works on a published template too, which is
  the quickest way to reproduce what a student is reporting.
* **Publish to students** — clears the draft flag. The template appears in the
  student portal immediately.
* **Unpublish** — puts a published template back to being a draft. Nothing is
  deleted: workspaces already running on it keep running, exactly as when closing a
  template. New students simply stop being offered it.

What a draft means for students:

* It is not in their picker and a request naming it is refused — **including from a
  student who already has a workspace on it**. That is the difference from closing a
  template, which deliberately keeps working for the students already on it.
* It is absent from the student API, so its image, repo, environment variables and
  startup script are not readable by a logged-in student either.
* A lab whose every template is a draft disappears from the student portal
  altogether, the same way a closed lab does — except for students who already have
  a workspace there.
* Your trial workspace shows no **Slides** link in the IDE until the template is
  published, even when the template sets a `resource_link`. That link is served to a
  workspace on proof of a workspace token rather than of an identity, so a draft's
  link is not resolved at all while it is a draft.

**Try it**, **Publish to students** and **Unpublish** each take effect immediately,
with no confirmation, and each is recorded in the [audit log](audit-log.md) —
`lab.template_try`, `lab.template_publish` and `lab.template_unpublish`. A trial is
also audited as a workspace creation, like any other workspace.

### Resize a template

Each card in the **Templates on this lab** panel of a completed lab has a **Resize**
button. It opens a form in the card to change the template's CPU and memory after the
lab is deployed:

* **CPU** and **Memory** are the request.
* **CPU Limit** and **Memory Limit** override the limit independently. Left blank, the
  limit equals the request.

A blank field means unset. Each submission of **Apply new size** replaces all four
values, it is not a patch: submit with all four blank and they are cleared. The fields
start with the template's current values.

The new size applies **only to workspaces created afterwards**. Workspaces that are
already running keep their old size and are not restarted; the form states how many are
running. To resize them, delete them and let the students create new ones.

A **devcontainer** template has two more rules:

* The sizes also size the next [image rebuild](#pre-baking-a-devcontainer-template).
* Its built-in sizing (500m CPU with a limit of 2, 2Gi memory, and a 5Gi
  ephemeral-storage reservation) applies only while all four fields are blank. Setting
  any value replaces that reservation. For this reason the form refuses a CPU without a
  Memory, or a Memory without a CPU.

The form also refuses a value that is not a valid quantity, zero or negative, a limit
lower than its request, a memory unit in a CPU field (`2Gi` in **CPU**) and a CPU unit
in a memory field (`500m` in **Memory**). The error shows as a toast and nothing is
saved.

Resizing is only available on a `completed` lab. A failed lab is edited as a whole
through [retry with an edited configuration](#retry-or-recreate-a-lab).

The [audit log](audit-log.md) records each resize as `lab.template_resources`.

### Close a lab or a template to new students

Closing stops new students from joining without touching anyone's work. Use it when a
session is full, when a template is being replaced, or at the end of a workshop while
participants finish up.

![A closed template next to an open one](screens/template-closed.png){width=700}

* **One template**: each card in the **Templates on this lab** panel has a **Close to
  new students** button. A card showing a **Draft** badge does not — no student can
  see that template in the first place, so closing it would mean nothing; use
  [Unpublish](#trial-a-template-before-students-see-it) if what you want is to pull
  a live template back out of the portal.
* **The whole lab**: the strip at the top of the **Workspaces & Templates** tab has a
  **Close lab to new students** button. A closed lab also shows a **Closed** badge in
  the page header and in the labs list.

Both take effect immediately, with no confirmation, because nothing is deleted and
**Reopen** (or **Reopen lab**) undoes it.

What changes for students:

* Students without a workspace there no longer see the closed lab or template in the
  student portal, and a request for it is refused.
* Students who already have a workspace there keep it. It keeps running, it stays on
  their **My workspaces** page, and the closed lab or template still appears in their
  picker, marked as closed, so they can get their link and password back at any time.
  This is the one thing [Unpublish](#trial-a-template-before-students-see-it) does
  not do: an unpublished template is hidden from everyone, its own students
  included, so prefer closing at the end of a session.
* A closed lab disappears from the [feedback form](feedbacks.md) the same way: only
  students with a workspace on it can still pick it. Collect feedback before closing
  the lab if you want it from everyone.

What doesn't change:

* Workspace lifetimes and the lab's deletion date still apply to existing workspaces.
* A closed template stays [pre-pulled](#image-pre-pull) and keeps its baked image, so
  reopening it is instant.
* A closed template can still be baked, exported,
  [promoted](#promote-a-template-to-another-lab) and removed.
* Closing every template of a lab has the same effect for students as closing the lab.
* A lab that is closed when you destroy and recreate it comes back closed.

The [audit log](audit-log.md) records each close and reopen.

#### Close it on a schedule

A lab can close itself at a date and time you choose, for instance at the end of a
workshop. Set **Close to New Students** (a **Date** and an optional **Time**, 23:59 by
default) in the creation wizard's [Lifecycle step](admin-lab-creation.md#close-to-new-students),
or later in the **Lifecycle & Cleanup** section of a completed lab's detail page. While the
lab is still open, the **Workspaces & Templates** strip reads "Closes to new students
automatically on <date>." and the lab's lifecycle strip shows a **Scheduled close** point.

* Students are turned away from the moment the date passes. This does not wait for the
  next cleanup pass.
* The date must be in the future. The lifecycle form refuses a past one; to close a lab
  right now, use **Close lab to new students**.
* At the date the lab behaves exactly as one you closed by hand: the **Closed** badge
  appears, students see what they see for a closed lab, and nothing is deleted.
* The schedule is then spent and cleared, so **Reopen lab** works normally and the lab is
  not closed again on the next check. Clearing the date in the form removes a schedule
  you no longer want.
* A schedule still in the future survives a manual close and reopen: reopening a lab
  now says nothing about tonight's close. Only a date that has already passed is dropped
  on reopen.
* It is independent of the lab's deletion date. Closing never destroys the lab; the
  deletion date still decides when that happens.
* A [recreated](#retry-or-recreate-a-lab) lab drops a close date that is already in the past.
* The in-lab [student portal](student-portal.md) honours the schedule on its own, even if
  the central instance is down.

The close is applied by the cleanup service, which runs every
`CLEANUP_INTERVAL_MINUTES` (default 5), and is recorded in the [audit log](audit-log.md)
as `lab.disable` by `system`, with the lab name and the scheduled time as detail.

Closing is different from removing: [removing a template](#remove-a-template-from-a-lab)
deletes its workspaces.

### Remove a template from a lab

Each card in the **Templates on this lab** panel has a **Remove** button. Removing a
template takes it off the lab, so students can no longer pick it, and **deletes every
student workspace created from it**.

Clicking **Remove** doesn't delete anything yet. It opens a confirmation inside the card,
and the card's border turns red:

![Remove template confirmation](screens/remove-template-confirm.png){width=480}

* If students have workspaces from that template, the confirmation lists their owners and
  the button reads **Remove template and N workspaces**. Anything a student hasn't pushed
  to git is lost with their workspace.
* If no one uses the template, the confirmation says so and the button reads **Remove
  template**.
* **Cancel** closes the confirmation without changing anything.

Once it's done, the page reloads on the **Workspaces & Templates** tab and a toast reports
the result. Each deleted workspace appears as a deletion in **History**, and the
[audit log](audit-log.md) records the template removal and the workspace deletions.

A few rules:

* **A lab always keeps at least one template.** A lab with a single template shows no
  **Remove** button. [Add a template](#add-a-template-to-an-existing-lab) first if you want
  to replace it.
* **The template is removed even if some workspaces can't be deleted**, for example when
  the cluster is unreachable or a delete fails. The toast then tells you how many were left
  behind. They still appear under **Active Workspaces**, reported as not attributed to a
  template, and you can delete them from there.
* A pre-baked image for the template is forgotten, and the template's images stop being
  [pre-pulled](#image-pre-pull) onto the nodes. The image itself stays in its registry.
* Workspaces from before template attribution existed have no template recorded, so
  removing a template can't identify them and leaves them running. Delete them from
  **Active Workspaces** if needed.

### Edit a lab's lifecycle

The **Lifecycle & Cleanup** section of a completed lab's detail page has an inline form
for changing the **Workspace Lifetime** and **Lab Deletion** date/time set during
creation (see [Cleaning Configuration](admin-lab-creation.md#cleaning-configuration-step-7) above) without
recreating the lab — this replaces the old **Edit Lifecycle** modal:

![Lifecycle & Cleanup form](screens/edit-lifecycle.png){width=700}

> **Note:** this screenshot still shows the old modal and needs retaking against the
> inline form described here, which also has the **Pause Idle Workspaces** field.

* Change the workspace lifetime value/unit, or clear it (`0` or empty) to disable
  automatic workspace cleanup.
* Set, change, or clear **Pause Idle Workspaces** (minutes, `0` or empty to disable, 
  otherwise at least `10`). See
  [Pause Idle Workspaces](admin-lab-creation.md#pause-idle-workspaces) for how idleness
  is decided and what protects a student who is working. Disabling it does not resume
  workspaces that are already paused — their owners do, from the student pages.
  It has no effect on [OpenChamber](templates.md#ai-labs-with-openchamber) templates,
  which are never auto-paused; pause those from the workspace list below when you need to.
* Set, change, or clear **Close to New Students** (a date and an optional time, 23:59
  by default). A cleared date removes the schedule; a date must be in the future, and the
  form refuses a past one. See [Close it on a schedule](#close-it-on-a-schedule).
* Set, change, or clear the lab's scheduled deletion date and time. A cleared date
  disables scheduled lab deletion; a date must be in the future.

A paused workspace stays in the lab's workspace list with a ⏸ **stopped** status, which
is also available in the status filter. It still counts against the workspace lifetime
and is deleted with the lab like any other.

On save, a toast confirms the update and the page refreshes to show the new values —
including the cleanup history table further down this section, which records every
automatic sweep that has run. The new policy takes effect on the cleanup service's next
check.

## Lab credentials (private registries and repositories)

A lab whose workspaces use a private image or clone a private repository needs
credentials. Add them at either of two points:

* **During creation** — the **Workspace Templates** step of the wizard has a
  *Credentials* section at the top. Tokens entered there are held in memory and written
  to the cluster the moment it finishes provisioning, before the lab reports ready.
* **After the lab is up** — expand **Credentials** in the lab detail page's **Workspaces
  & Templates** section.

Two kinds:

* **Container registry** — a server, username and token. Referenced from a
  workspace template as `image_pull_secrets`, and by a devcontainer template as
  `devcontainer.registry_auth_secret`.
* **Git repository** — a username and token. Referenced from a workspace template
  as `git_auth_secret`. In the wizard's **Build with a form** path a single git
  credential is wired into every template with a private repo automatically; with
  several, pick the one each template uses under its **Image & private access → Git
  credential**. Leave the username blank and it defaults to `oauth2`, which is what
  GitLab expects with a personal access token.

The panel shows the exact line to paste into your template, and lists credentials
created out of band with `kubectl` alongside the ones added here.

How the token is handled, and what follows from it:

* **It is written straight to the lab's cluster and not kept by EasyLab.** It is
  never stored in the lab configuration, so it cannot appear in the job file, the
  jobs API, or the templates export — a template names a credential, it never
  contains one.
* **The Secret lives in the cluster.** Entered in the wizard, a token waits in
  memory only until provisioning finishes; entered on the lab detail page, it is
  written immediately. Either way EasyLab keeps no copy — which is why a wizard
  token is lost if the server restarts mid-provisioning, and the lab then shows the
  credential as pending rather than failing a student first.
* **Destroying a lab destroys its credentials.** Recreating a lab prompts you to
  re-enter the tokens, with the names and types carried over; a retried lab keeps
  them.
* **Saving over a name rotates it.** Running workspaces keep the old token until
  they are recreated.
* **A referenced-but-missing credential is flagged.** If a template names a
  credential the cluster does not have, the Credentials panel says which one.

Full reference, including the `kubectl` equivalents and the difference between
`image_pull_secrets` and `devcontainer.registry_auth_secret`, is in
[Workspace templates](templates.md#private-registries-and-repositories).

## Workspace access

Each student workspace is a code-server pod exposed (when a domain is
configured) at `https://{workspace}.{domain}/`. Access is gated by a per-student
**password** that EasyLab generates and shows to the student on the portal. The
student enters it on code-server's own login page when they open their
workspace, and EasyLab's own student authentication protects the portal itself.

### Opening a student's workspace

To check a student's work or help them debug, open their workspace yourself: in
the **Active Workspaces** tab, click the **Open Workspace** button of the row
(next to **Delete**). The workspace opens in a new tab and EasyLab signs you in,
so you land straight in the student's code-server IDE — files, editor and
terminal — without needing their password. It works from any browser; nothing
has to be installed on your laptop.

![Open Workspace button in the Active Workspaces tab](screens/workspace-open.png){width=850}

The button only appears once the workspace is up and has a URL; a workspace that
is still starting cannot be opened yet.

Things to know:

* You get the **same access as the student**: anything you edit or run is done in
  their environment. The student can stay connected at the same time, but
  code-server does not show each other's cursors.
* The student is told. Their workspace card on **My workspaces** shows *"A teacher
  opened this workspace on …"* with the date and time of the latest open.
* Each open is recorded in the [audit log](audit-log.md) as `workspace.open`, and
  in the lab's **Activity** tab.

### Certificates repair themselves

A workspace's Ingress used to be written once, at creation, and never revisited.
If the lab's HTTPS settings changed afterwards — a DNS provider was added, so a
shared wildcard certificate replaced the per-host ones, or the `ClusterIssuer`
was renamed — workspaces created before the change kept pointing at a certificate
nothing issues, and Traefik served its own self-signed default instead. The
browser then warned on every workspace for the rest of the workshop.

EasyLab now reconciles that automatically: each time a workspace is opened or its
status is refreshed, its Ingress' TLS secret, `cert-manager.io/cluster-issuer`
annotation and ingress class are compared against the lab's current settings and
corrected if they differ. Nothing else is touched — in particular **the
workspace's URL never changes**, so links already handed to students keep working.
Workspaces served over the `nip.io` fallback have no certificate source to move
to and are left exactly as they are.

You do not need to recreate or destroy anything: fix the lab's DNS/HTTPS settings,
have the students reload their workspace, and the certificate follows. The same
reconciliation applies to the in-cluster registry's own Ingress, which is what a
devcontainer image pull has to trust.
