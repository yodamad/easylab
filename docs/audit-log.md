---
icon: lucide/scroll-text
title: Audit Log
---
# Audit Log

EasyLab records a lightweight audit trail of lab, workspace, and credential actions: who did what, and when.

## Viewing the audit log

Navigate to **Audit Log** in the admin sidebar. The page lists the 200 most recent recorded actions, newest first:

* **Time** — when the action was recorded
* **Actor** — the email of the person who performed the action, or a generic label (see the identity caveat below)
* **Role** — `admin`, `student`, or `system`
* **Action** — e.g. `lab.create`, `workspace.delete`, `credentials.set`
* **Lab** — the affected lab's ID, when applicable
* **Detail** — a short, human-readable note (stack name, workspace name, or similar) — never a credential, kubeconfig, or secret

If nothing has been recorded yet, an empty state is displayed.

A single lab's own entries are also shown, pre-filtered, in the **Activity** section of
its [detail page](admin-lab-management.md#the-lab-detail-page) — handy when you only care about one
lab's history rather than scanning the global log.

## What's tracked

* Lab actions: create, dry run, launch, destroy, retry (with or without an edited configuration), recreate, delete, template upload, template removal, template promotion from another lab (`lab.template_promote`, recorded on the target lab — including a lab created by the promotion itself, where it sits beside that lab's `lab.create`), lifecycle edit, closing or reopening a lab to new students (`lab.disable` / `lab.enable`), closing or reopening one template (`lab.template_disable` / `lab.template_enable`, with the template name as detail), publishing a template to students or putting it back to being a draft (`lab.template_publish` / `lab.template_unpublish`, with the template name as detail), [trialling one](admin-lab-management.md#trial-a-template-before-students-see-it) (`lab.template_try`, likewise), [resizing a template](admin-lab-management.md#resize-a-template) (`lab.template_resources`, with the template and its four values as detail, a blank one shown as `(default)`), sending a message to the lab's students (`lab.notify`, with the recipient, the level and the lifetime as detail — never the message text) and taking one down early (`lab.notify_cancel`)
* [Help requests](help-requests.md): a student raising one (`lab.help_request`, role `student`, with where it came from — `portal` or `ide` — as detail) or withdrawing it (`lab.help_cancel`, role `student`), and an admin picking one up (`lab.help_ack`) or resolving it (`lab.help_resolve`), both role `admin`, with the student as detail. The student's note itself is never recorded, just as a message's text never is
* Workspace actions: student-initiated creation, student-initiated deletion (**Delete workspace** / **Delete all** on the My workspaces page), admin-initiated deletion (single, bulk, or as part of removing a template), an admin opening a student's workspace (`workspace.open`), a workspace being paused for inactivity (`workspace.stop`, role `system`, with the idle timeout as detail) and its owner resuming it (`workspace.resume`). An admin's [template trial](admin-lab-management.md#trial-a-template-before-students-see-it) is a workspace like any other, so it is recorded as `workspace.create` with role `admin` beside its `lab.template_try` — and a second **Try it** on a trial that had been paused records `workspace.resume`, also with role `admin`
* Credential changes: saving OVH or Azure credentials (the credential values themselves are never recorded)
* [Credential storage](admin.md#credential-storage) actions: setting or changing the passphrase (`credential_vault.set_passphrase` / `credential_vault.change_passphrase`), unlocking (`credential_vault.unlock`), a failed unlock (`credential_vault.unlock_failed`), locking (`credential_vault.lock`) and resetting (`credential_vault.reset`) — never the passphrase
* [DNS profile](admin.md#dns-profiles) changes: `dns_profile.create`, `dns_profile.update`, `dns_profile.delete`, with the profile name and provider as detail — never its credentials
* [Cluster profile](admin.md#cluster-profiles) changes: `cluster_profile.create`, `cluster_profile.update`, `cluster_profile.delete`, with the profile name as detail — never its kubeconfig
* [Detect from cluster](admin-lab-creation.md#detect-from-cluster) scans (`cluster.detect`), recorded whenever an admin runs one, whether from the wizard or from the [promote-to-a-new-lab](admin-lab-management.md#to-a-new-lab) page, with only what was found as detail (Kubernetes version, node count, ingress controller location and class, cert-manager namespace and ClusterIssuer count, warning count) — never the kubeconfig or the API server address
* Admin viewing the shared student portal login password
* Admin saving the [GitHub login](github.md) settings (`github_auth.update`, with whether it is enabled and for which organizations as detail — never the client secret)
* Admin saving the [GitLab login](gitlab.md) settings (`gitlab_auth.update`, with whether it is enabled, the GitLab host and the allowed groups as detail — never the secret)
* Automatic (system) actions: workspaces deleted for exceeding their configured lifetime, labs auto-destroyed past their scheduled deletion date, and labs closed to new students when their scheduled close date is reached (`lab.disable`, actor `system`, with the lab name and the scheduled time as detail)

## Admin identity caveat

EasyLab's classic admin login is a single shared password (`LAB_ADMIN_PASSWORD`) with no concept of individual admin accounts — so an action taken by an admin who signed in this way is recorded with the generic actor **admin**, not a name. If [Azure AD admin login](azure-ad.md) is configured, the real signed-in email is used instead, since that flow verifies the admin's identity against your directory.

Student actions (workspace creation and deletion) are recorded against the email of the session that took them. How much that email is worth depends on how the student signed in: with [Microsoft](azure-ad.md), [GitHub](github.md) or [GitLab](gitlab.md) sign-in it was verified by that provider, but on the shared-password form the student types it themselves and only the shared password is checked — so it identifies an individual no more strongly than that password is kept. For a workshop where the audit trail matters, use a provider sign-in and turn off password sign-in for students.
