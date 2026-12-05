---
icon: lucide/user-circle
---

# Student Space

As a student, you have access to the student space to request new development environments or to retrieve information about your environments.

You can request **one workspace per template per lab**. If a lab has multiple templates (e.g. Docker, Go), you can request one workspace for each — so multiple workspaces in the same lab. Across different labs you can have even more workspaces running simultaneously.

Every student page shows the EasyLab copyright and version in a footer at the bottom of the page. The version reflects the latest Git tag the binary was built from (`dev` for local/untagged builds).

Your organiser may have put their own logo, name, tagline and colour on these pages, so what you see can look different from the screenshots below. The pages and the steps are the same either way, and the footer then reads your organiser's name followed by *powered by EasyLab*.

!!! note "Which address do I use?"
    Your workshop organiser gives you the address of the student space. It is either a
    shared one for every lab, or one dedicated to your lab (the lab's own domain). A
    dedicated one works exactly as described on this page, shows only that lab, and
    opens straight on the login page. Each address has its own password, so use the one
    your organiser gave you alongside that address. Organisers: see
    [In-lab student portal](student-portal.md).

## Login

To access the student portal, you must log in with:

* **Email** — your email address (used to identify you and create your workspace)
* **Student Password** — provided by the workshop organiser

Your email is validated on submission and stored in your session. It will be pre-filled automatically on all subsequent pages so you don't need to enter it again. It is also what identifies your workspaces, so use the same address each time: signing in with a different address — including the same name at another domain, such as `you@team.example.com` instead of `you@example.com` — gives you a separate, empty workspace rather than the one you were working in. Capitalisation and surrounding spaces do not matter.

After 5 failed password attempts from the same client (IP address), further attempts from that client are locked out for 15 minutes as a brute-force protection — even with the right password. Other students are not affected, unless they reach EasyLab from the same public IP address (for example a venue network behind one NAT). If you're locked out, wait 15 minutes and try again, or use Azure AD, GitHub or GitLab login if your workshop offers it.

![Student Login](screens/student-login.png){width=45%}

The login page follows your system's light or dark preference. Use the sun/moon button in the top-right corner to switch theme; your choice is remembered in the browser.

![Student Login in light theme](screens/student-login-light.png){width=45%}

### Azure AD login (optional)

If the workshop organiser has configured Azure AD authentication, a **Sign in with Microsoft** button is displayed at the top of the login page, above the password form. Click it to authenticate with your Microsoft account — any valid account in the organisation's tenant is accepted. No separate student password is required via this method.

After a successful Azure AD login, your workspace account is created automatically using your Microsoft email address, exactly as with the password-based flow.

If the organiser has also enabled **Disable password login for students**, the password form is hidden entirely and only the Microsoft login button is shown.

### GitHub login (optional)

If the workshop organiser has configured [GitHub login](github.md), a **Sign in with GitHub** button is displayed at the top of the login page, above the password form. Click it and authorize EasyLab on GitHub — no student password is required. EasyLab only reads your GitHub username (and, if the organiser restricted access, whether you belong to the workshop's GitHub organization).

After a successful GitHub login you are identified by your GitHub username, shown in EasyLab as `<username>@users.noreply.github.com`, and your workspaces are created under that name.

If the organiser limited sign-in to a GitHub organization you are not a member of, you are sent back to the login page with a message — ask your instructor for access.

If the organiser has turned off password sign-in, the password form is hidden and only the sign-in buttons are shown.

![Student GitHub login](screens/student-login-github.png){width=45%}

### GitLab login (optional)

If the workshop organiser has configured [GitLab login](gitlab.md), a **Sign in with GitLab** button is displayed at the top of the login page. It takes you to gitlab.com, or to the GitLab instance chosen by the organiser, where you authorize EasyLab — no student password is required. EasyLab only reads your GitLab username and the groups you belong to.

After a successful GitLab login you are identified by your GitLab username, shown in EasyLab as `<username>@users.noreply.<gitlab host>`, and your workspaces are created under that name.

If the organiser limited sign-in to a GitLab group you are not a member of, you are sent back to the login page with a message — ask your instructor for access.

![Student GitLab login](screens/student-login-gitlab.png){width=45%}

## Request a new development environment

The **Request a workspace** page is where you land after login. It allows you to request a new development environment. Your existing workspaces live on a separate **My workspaces** page — switch between the two any time with the **Request a workspace** / **My workspaces** tabs in the header — so this page stays focused on the single task of requesting one.

You need to provide:

* [x] the **lab (environment)** you want to use — available labs appear as selectable cards, each showing the lab name and, when the organiser set one, a short description of what it's for. When only one lab is available it is selected for you.
* [x] the **template** — once you pick a lab, its templates appear as selectable cards. Each card shows the template name, a short description of what it provides, and its IDE, resources, and source repository, so you can tell them apart before choosing. If the organiser added a link to the slides or website for a template, its card also has a **Slides** row at the bottom, showing the link's hostname. Clicking it opens the slides in a new tab, without selecting the template. When a lab has a single template it is selected for you.

Your email address is automatically filled in from your login session and is not editable on this form.

The organiser can close a lab or a template to new students, and can schedule a lab to close itself at a given date and time. A closed one no longer appears here unless you already have a workspace on it. In that case its card has a dashed border and reads *"Closed to new students. Your workspace is still here."*, and the button becomes **Open my workspace**: it gives you back the link and connection token of your existing workspace instead of creating a new one. Your workspace also stays on the **My workspaces** page.

An organiser can also keep a template **unpublished** while they are still getting it working. An unpublished template is not listed here at all, and neither is a lab whose templates are all unpublished — there would be nothing to request on it. This is not the same as a closed one: if a template you already have a workspace on is unpublished, it stops being offered here, though your workspace keeps running and stays on the **My workspaces** page. Ask your organiser if a lab or environment you expected is missing.

![A closed template you still have a workspace on](screens/student-closed-template.png){width=85%}

Then, you'll get all information needed to connect to your workspace!

Just use the provided link and credentials to connect to your workspace. A **View my workspaces →** link takes you to the My workspaces page, where the new workspace is already listed.

The **connection token** is the password your workspace asks for when you open its URL directly. It is shown here, when you request the workspace; the My workspaces page does not display it. With code-server you rarely need it — **Open workspace** on the My workspaces page signs you in for you, and does the same on an [OpenChamber](#openchamber-workspaces) workspace; you only need the token if you open the URL directly, or in the rare case the [password page](#openchamber-workspaces) is shown.

!!! info "Waiting for DNS"
    Right after a workspace starts you may briefly see *"Workspace is up — waiting for DNS to propagate..."*. On a lab with a public domain, the workspace address is created in DNS when the environment is provisioned and can take up to a minute to become resolvable. EasyLab holds back the **Open** button until the address actually resolves, so you are not handed a link that fails with `DNS_PROBE_FINISHED_NXDOMAIN`. When the button turns green, the workspace is reachable.

If the template has a slides link, the **Access Environment** step also shows a **Follow the workshop slides** block with an **Open slides** button that opens them in a new tab.

![Slides link in the Access Environment step](screens/student-step3-slides.png){width=85%}

![Request a new development environment](screens/lab-create.png){width=85%}

## My workspaces

**My workspaces** is its own page, reached from the **My workspaces** tab in the header (or the **View my workspaces →** link shown after you request one). It displays a card for each workspace you have requested — across different labs and different templates within the same lab. Only your own workspaces are shown. When you have none yet, the page invites you to request your first one.

![My workspaces](screens/workspace-data.png){width=75%}

### Filter by template

When your workspaces come from more than one template, a row of chips sits above the list: **All**, then one chip per template, each with the number of workspaces behind it. Click a chip to list only the workspaces from that template, and **All** to bring the rest back. The count next to the page title follows along, reading for example *"2 of 7 workspaces"* while a chip is selected.

The row only appears when there is a choice to make — if every workspace you have comes from the same template, there is nothing to filter and the chips are left out. If you delete the last workspace from the template you were filtering by, the list goes back to showing all of them.

### Paging through a long list

The list shows ten workspaces at a time. Past that, a pager at the bottom gives you **Previous** and **Next** and says which workspaces you are looking at — *"Showing 1–10 of 23"*. Choosing a template chip takes you back to the first page. With ten workspaces or fewer there is no pager at all.

### Find your workspaces on another device

Your workspaces follow your login, not your browser. Nothing is stored on your laptop: sign in to the student portal from another computer with the **same email** (or the same Microsoft, GitHub or GitLab account) and **My workspaces** lists the same workspaces, ready to open.

!!! info "Sign in the same way"
    A workspace belongs to the name before the `@` of the email you signed in with. Signing in with a different email, or with a different provider that gives you a different username, shows a different list.

If a lab cannot be reached when the page loads, a message says that some workspaces may be missing from the list. Reload the page a moment later.

### Workspace cards

Each card is collapsed by default and expands when you click its header (or the chevron), so a long list stays scannable. Even collapsed, a card always shows the essentials — its name, the **lab** and **template** it uses, and its auto-deletion badge — so you can tell workspaces apart without opening them. When the organiser set a slides link for the template, an outline **Open slides** button sits next to the **Open workspace** button and opens the slides in a new tab.

Collapsed, each card shows:

* **Workspace name** — the name assigned to your workspace
* **Lab** and **Template** — the lab and workspace template this environment was created from, shown as small chips
* **Auto-deletion date** — when your workspace will be deleted automatically, shown as an amber *"⏳ Auto-deletes …"* badge with the date and hour. It only appears when the lab schedules a deletion (either a per-workspace lifetime or a lab-wide end date); if the lab sets no expiry, no badge is shown. Save anything you want to keep before this time.

* **Paused badge** — an amber *"⏸ Paused"* chip when the workspace was paused after a period of inactivity (see [Paused workspaces](#paused-workspaces) below).

* **Teacher access note** — if a teacher opened your workspace (to check your work or help you debug), the card says *"A teacher opened this workspace on …"* with the date and time of the latest time they did. Nothing is shown when no teacher has opened it.

Expand the card to reveal the rest:

* **Workspace URL** — direct link to your workspace (with a copy button)
* **Email** — the email you are signed in with (with a copy button)
* **Created at** — when the workspace was created
* **Slides** — the template's slides link, when the organiser set one

An **Open workspace** button is available on each card header — you don't need to expand the card to use it. It works the same on code-server and [OpenChamber](#openchamber-workspaces) workspaces; hover it to see which IDE it opens. Click it to open the workspace in a new tab — EasyLab resolves the workspace URL automatically so you don't need to copy it manually. It also signs you in, on code-server and on OpenChamber, so you land straight in the IDE without typing a password. The card does not show the workspace's connection token: if you open the workspace URL directly, you are asked for the token you were given when you requested the workspace.

### OpenChamber workspaces

On a lab about working with AI agents, your workspace runs
[OpenChamber](https://github.com/openchamber/openchamber) instead of code-server: a
web interface for running and reviewing an AI coding agent's work.

Two things work differently:

* **You are signed in for you.** Click **Open workspace** and you land straight in
  OpenChamber, already signed in — there is no password to copy or paste, exactly as
  with code-server.
* **Add your project on first login.** Your workshop repository is already cloned,
  but OpenChamber does not open it by itself. Click **+** (or *Add project* in the
  command palette) and pick `~/project`. You only do this once.

Your agent chats, plans and files all live on the workspace's own volume, so they
survive a restart.

!!! info "When you are still shown the password"
    In rare cases EasyLab cannot sign you in automatically: the workspace was created
    before this was supported, or an admin opens it from a page that is not on the
    lab's domain. **Open workspace** then shows a page with the workspace password,
    a **Copy password** button and a link through to your workspace. Paste the password
    at OpenChamber's login prompt once; it works as it always did, and OpenChamber
    remembers your browser afterwards. The same password is what you type if you open
    the workspace URL directly instead of using the button.

### Paused workspaces

The organiser can have workspaces that nobody is using paused automatically. A workspace counts as in use for as long as its code-server tab is open, so this only happens after you have closed the tab — or your laptop has been asleep or offline — for a while. OpenChamber workspaces are never paused automatically, so an agent you leave working keeps going.

A paused workspace keeps **all its files**, its URL and its password; its card shows an amber *"⏸ Paused"* chip:

![A paused workspace on My workspaces](screens/student-workspace-paused.png){width=700}

To bring it back:

* On **My workspaces**, click **Open workspace**. A message tells you the workspace is starting again; click **Open workspace** once more a moment later to get in.
* On **Request a workspace**, a paused workspace shows *"⏸ Workspace paused after inactivity"* with a **Resume** button. Requesting the same template again resumes it too.

What does not survive a pause is anything that was *running*: open terminals and the commands in them. If you need to leave a long command running, keep the code-server tab open.

### Managing workspaces

* **Delete workspace** (at the bottom of an expanded card) — Delete a single workspace. It is removed from the lab (its environment is shut down and deleted) and from your list.
* **Delete all** (next to the page title) — Delete all your workspaces at once, in the same way. It means *all* of them, including any a template filter is currently hiding: when some are filtered out of view, the confirmation says how many are going and how many of those you cannot see.

Both ask you to confirm first.

!!! warning "Deleting removes everything in the workspace"
    The workspace itself is deleted from the lab, along with everything saved in it. Push or download anything you want to keep first. Once it is deleted, you can request a new workspace for that template from the **Request a workspace** page.

If a workspace cannot be deleted from the lab (for example the lab is temporarily unreachable), it stays in the list and a message asks you to try again. A workspace that is already gone — deleted by the organiser or by its auto-deletion date — no longer appears in the list.

## Messages from your admin

During a workshop your admin can send a short message to everyone in the lab, or to you
alone — a break, a change of exercise, a warning that something is about to restart.

A message shows up as a banner at the top of the student portal, and it goes away on its
own after a few minutes. There is nothing to dismiss.

![Messages from your admin on the student portal](screens/student-notification.png){width=700}

### See them while you are working in your IDE

You will be in your workspace rather than on this page most of the time, so there are two
more ways a message reaches you:

* **Inside your IDE** — nothing to set up. Three things happen in code-server:
    * The message pops up as a notification, bottom right, starting with
      **Instructor:** so you know who it is from. It has an **Open messages** button.
    * A **megaphone** stays in the status bar, bottom left, for as long as any message is
      still up. It shows the most recent message, and turns amber if one of them is a
      warning. Hover it to read everything that is up.
    * Click the megaphone (or the **Open messages** button, or run **EasyLab: Show
      workshop messages** from the command palette) to open a **Workshop messages** panel
      beside your editor. It lists every message still up, with when it was sent and how
      long it has left. Opening it does not move your cursor: you keep typing where you were.

    You never have to dismiss anything. Messages clear themselves when their time runs out,
    and the megaphone disappears with the last one.

    If the template has a slides link, the same extension adds a **Slides** item (book icon) to the status bar, an **EasyLab: Open slides** command to the command palette, and a one-time *"Your workshop slides are available."* message with an **Open slides** button. This applies to workspaces created after the slides feature was added; an older workspace gets the link only when all the lab's templates share one link.
* **As a desktop notification** — press the **bell** in the portal header once and allow
  notifications when your browser asks. From then on, messages pop up over whatever you
  are doing, as long as a portal tab is still open somewhere. The bell turns green once
  notifications are on; if your browser has blocked them for this site, the bell is
  greyed out and you will need to allow them again in your browser's site settings.

If you have no EasyLab tab open and no workspace running, you will see the message the
next time you open the portal — provided it has not run out by then.

## Ask for help

Stuck, and nobody has noticed? Raise your hand without leaving your desk.

1. Click **Ask for help** in the portal header.
2. In the dialog, pick the **lab** you need help with. The picker only appears when you are
   in more than one lab.
3. Optionally, add a short note of up to 300 characters — "my pod will not start" is plenty.
4. Send it.

![Ask for help](screens/student-ask-for-help.png){width=700}

Your organiser sees your request in a queue, with your note, and how long you have been
waiting. The button then follows what happens to it:

* **Help requested** — your request is in the queue.
* **Help on the way** — an organiser has picked it up. You are not told who.

You can only have one open request per lab. Asking again updates your note and the time you
asked, but it does not put you back at the end of the queue, and it does not undo an
organiser having picked it up. If you sorted it out yourself, click **Withdraw** and the
request is removed. A request that nobody answers goes away on its own after four hours.

To help, the organiser can open your workspace. You are already told when a teacher does:
see the *Teacher access note* under [My workspaces](#my-workspaces).

### From inside your IDE

You do not have to leave code-server to ask. Either click the **Ask for help** button in the
status bar, bottom left, or run **EasyLab: Ask for help** from the command palette. A box
asks what you need help with; type a note, or leave it empty and press Enter to just ask
someone to come over. Press Escape to cancel. This reaches the same queue, and the portal
shows the request's state the next time you open it.

The button and the command are available in the same workspaces that get
[messages in the IDE](#see-them-while-you-are-working-in-your-ide). If your workspace does
not offer them, use the **Ask for help** button on the portal instead.

## Submit feedback

After completing a lab session, you can share your experience via the **Feedback** page: click the speech-bubble icon (*Share your feedback*) in the student portal header.

**Required fields:**

* **Lab** — Select the lab you attended from the dropdown.
* **Overall Rating** — Rate the session from 1 (Very Poor) to 5 (Excellent) using the star selector.
* **Difficulty Level** — Choose one: 😴 Too Easy / 🙂 A Bit Easy / 👍 Just Right / 🤔 Challenging / 🔥 Too Hard.

**Optional fields:**

* **Would you recommend this lab?** — Yes, definitely / Maybe / Not really.
* **Comments & Suggestions** — Free-text field (max 2000 characters) for any additional remarks.

Click **Submit Feedback** to send your response. A confirmation message appears on success. The form resets automatically so you can submit feedback for another lab if needed.

![Student feedback form](screens/feedback.png){width=45%}