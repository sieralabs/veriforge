import {
  addUserRepository,
  AuthApiError,
  deleteUserRepository,
  deleteUserReview,
  fetchMyDashboard,
  normalizePlan,
  normalizeSeverityThreshold,
  planDisplayLabel,
  updateUserPreferences,
  type AuthPlan,
  type SeverityThreshold,
  type UserDashboardPayload,
  type UserRepository,
  type UserReviewRecord,
} from './auth-client'

const REPO_FULL_NAME_PATTERN = /^[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+$/

export function isValidRepoFullName(value: string): boolean {
  return REPO_FULL_NAME_PATTERN.test(value.trim())
}

function isSafeHttpsGitHubUrl(raw: string | undefined): raw is string {
  if (!raw) return false
  try {
    const parsed = new URL(raw)
    return parsed.protocol === 'https:' && parsed.hostname === 'github.com'
  } catch {
    return false
  }
}

function formatDate(iso: string | undefined): string {
  if (!iso) return 'Just now'
  const date = new Date(iso)
  if (Number.isNaN(date.valueOf())) return 'Just now'
  return new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(date)
}

function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  text?: string,
  className?: string,
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag)
  if (text !== undefined) node.textContent = text
  if (className) node.className = className
  return node
}

function statusPillClass(status: string): string {
  if (status === 'completed') return 'vf-ud-status-pill is-completed'
  if (status === 'failed' || status === 'cancelled') return 'vf-ud-status-pill is-failed'
  return 'vf-ud-status-pill is-pending'
}

export type MountUserDashboardOptions = Readonly<{
  onNavigate?: (path: string) => void
  onUnauthorized?: () => void
  onUserUpdated?: () => void
  fetchImpl?: typeof fetch
}>

export function mountUserDashboardPage(
  container: HTMLElement,
  options: MountUserDashboardOptions = {},
): () => void {
  const controller = new AbortController()
  const { signal } = controller

  let data: UserDashboardPayload | null = null
  let repoFeedback: { tone: 'ok' | 'error'; message: string } | null = null
  let reviewFeedback: { tone: 'ok' | 'error'; message: string } | null = null
  let prefsFeedback: { tone: 'ok' | 'error'; message: string } | null = null
  let busyRepo = false
  let busyPrefs = false
  let deletingReviewId: string | null = null
  let deletingRepoId: string | null = null
  let renderController: AbortController | null = null

  function resetRenderListeners(): AbortSignal {
    renderController?.abort()
    renderController = new AbortController()
    signal.addEventListener('abort', () => renderController?.abort(), { once: true })
    return renderController.signal
  }

  function renderLoading(): void {
    resetRenderListeners()
    const root = el('div', undefined, 'vf-ud-root')
    const panel = el('section', undefined, 'vf-ud-panel')
    const head = el('div', undefined, 'vf-ud-panel-head')
    const copyWrap = el('div')
    copyWrap.append(
      el('h2', 'Loading your isolated dashboard…'),
      el('p', 'Fetching your personal review history, tracked repositories, and workspace preferences.'),
    )
    head.append(copyWrap)
    panel.append(head)
    root.append(panel)
    container.replaceChildren(root)
  }

  function renderLoadError(error: unknown): void {
    const rSignal = resetRenderListeners()
    const root = el('div', undefined, 'vf-ud-root')
    const panel = el('section', undefined, 'vf-ud-panel')
    const head = el('div', undefined, 'vf-ud-panel-head')
    const copyWrap = el('div')
    const message =
      error instanceof AuthApiError
        ? error.message
        : 'Could not load your personal dashboard right now.'
    copyWrap.append(el('h2', 'Unable to load personal dashboard'), el('p', message))
    const retryBtn = el('button', 'Try again', 'vf-ud-btn vf-ud-btn-primary') as HTMLButtonElement
    retryBtn.type = 'button'
    retryBtn.addEventListener('click', () => void loadDashboard(), { signal: rSignal })
    head.append(copyWrap, retryBtn)
    panel.append(head)
    root.append(panel)
    container.replaceChildren(root)
  }

  function renderDashboard(): void {
    if (!data || signal.aborted) return
    const payload = data
    const rSignal = resetRenderListeners()

    const root = el('div', undefined, 'vf-ud-root')
    root.dataset.workspaceSlug = payload.user.workspace_slug

    // 1. Personal Workspace Header
    const header = el('header', undefined, 'vf-ud-header')
    const identity = el('div', undefined, 'vf-ud-identity')
    const titleRow = el('div', undefined, 'vf-ud-title-row')
    const displayName =
      payload.user.display_name.trim() || payload.user.email.split('@')[0] || 'My'
    const h1 = el('h1', `${displayName}'s Dashboard`)
    const planPill = el(
      'span',
      planDisplayLabel(payload.user.plan),
      `vf-plan-pill is-${payload.user.plan}`,
    )
    titleRow.append(h1, planPill)

    const metaRow = el('div', undefined, 'vf-ud-meta-row')
    const slugBadge = el('span', payload.user.workspace_slug, 'vf-ud-slug-badge')
    const emailText = el('span', payload.user.email)
    const tenantBadge = el('span', undefined, 'vf-auth-isolation-pill')
    const tenantDot = el('span', undefined, 'vf-auth-isolation-dot')
    tenantDot.setAttribute('aria-hidden', 'true')
    tenantBadge.append(
      tenantDot,
      document.createTextNode('Isolated tenant · Only you can see this dashboard'),
    )
    metaRow.append(slugBadge, emailText, tenantBadge)
    identity.append(titleRow, metaRow)
    header.append(identity)

    // 2. 4 Live KPI Cards
    const kpis = el('section', undefined, 'vf-ud-kpis')
    kpis.setAttribute('aria-label', 'Personal workspace metrics')
    const kpiDefs = [
      {
        label: 'Reviews Run',
        value: String(payload.summary.total_reviews),
        hint: `${payload.summary.completed_reviews} completed`,
        tone: '',
      },
      {
        label: 'Findings Verified',
        value: String(payload.summary.total_findings),
        hint: 'Citation-checked across your reviews',
        tone: 'is-emerald',
      },
      {
        label: 'High / Critical',
        value: String(payload.summary.high_critical_findings),
        hint: 'Priority security & reliability defects',
        tone: 'is-amber',
      },
      {
        label: 'Tracked Repos',
        value: String(payload.summary.repositories_count),
        hint: 'Scoped to your isolated workspace',
        tone: '',
      },
    ] as const
    for (const item of kpiDefs) {
      const card = el('article', undefined, 'vf-ud-kpi')
      card.append(
        el('span', item.label, 'vf-ud-kpi-label'),
        el('strong', item.value, `vf-ud-kpi-value${item.tone ? ` ${item.tone}` : ''}`),
        el('span', item.hint, 'vf-ud-kpi-hint'),
      )
      kpis.append(card)
    }

    // 3. Quick PR Review Launcher
    const launcherPanel = el('section', undefined, 'vf-ud-panel')
    launcherPanel.setAttribute('aria-label', 'Quick PR review launcher')
    const launcherHead = el('div', undefined, 'vf-ud-panel-head')
    const launcherHeadText = el('div')
    launcherHeadText.append(
      el('h2', 'Quick PR Review Launcher'),
      el(
        'p',
        'Paste any public GitHub pull request URL to run a verified review — results sync automatically into your personal dashboard.',
      ),
    )
    launcherHead.append(launcherHeadText)

    const launcherForm = el('form', undefined, 'vf-ud-launcher-form') as HTMLFormElement
    const launcherInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    launcherInput.type = 'url'
    launcherInput.name = 'pr_url'
    launcherInput.placeholder = 'https://github.com/owner/repo/pull/123'
    launcherInput.setAttribute('aria-label', 'GitHub pull request URL')
    const launcherBtn = el('button', 'Run Verified Review →', 'vf-ud-btn vf-ud-btn-primary') as HTMLButtonElement
    launcherBtn.type = 'submit'
    launcherForm.append(launcherInput, launcherBtn)
    launcherForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        const rawUrl = launcherInput.value.trim()
        const target = rawUrl ? `/review?pr=${encodeURIComponent(rawUrl)}` : '/review'
        options.onNavigate?.(target)
      },
      { signal: rSignal },
    )
    launcherPanel.append(launcherHead, launcherForm)

    // 4. Main 2-column grid: Left = My Review History, Right = My Repositories + Preferences
    const grid = el('div', undefined, 'vf-ud-grid')

    // 4a. My Review History Panel
    const reviewsPanel = el('section', undefined, 'vf-ud-panel')
    reviewsPanel.setAttribute('aria-label', 'My review history')
    const reviewsHead = el('div', undefined, 'vf-ud-panel-head')
    const reviewsHeadText = el('div')
    reviewsHeadText.append(
      el('h2', 'My Review History'),
      el('p', 'Reviews run while signed in are stored privately inside your tenant.'),
    )
    reviewsHead.append(reviewsHeadText)
    reviewsPanel.append(reviewsHead)

    if (reviewFeedback) {
      const fb = el('div', reviewFeedback.message, `vf-ud-feedback is-${reviewFeedback.tone}`)
      fb.setAttribute('role', reviewFeedback.tone === 'error' ? 'alert' : 'status')
      reviewsPanel.append(fb)
    }

    if (payload.reviews.length === 0) {
      reviewsPanel.append(
        el(
          'div',
          'No personal reviews yet. Launch a public PR review above and it will appear here automatically.',
          'vf-ud-empty',
        ),
      )
    } else {
      const reviewList = el('div', undefined, 'vf-ud-list')
      for (const review of payload.reviews) {
        reviewList.append(buildReviewRow(review, rSignal))
      }
      reviewsPanel.append(reviewList)
    }

    // 4b. Right column stack: Repositories + Preferences
    const rightStack = el('div', undefined, 'vf-ud-stack')

    // My Repositories Panel
    const reposPanel = el('section', undefined, 'vf-ud-panel')
    reposPanel.setAttribute('aria-label', 'My repositories')
    const reposHead = el('div', undefined, 'vf-ud-panel-head')
    const reposHeadText = el('div')
    reposHeadText.append(
      el('h2', 'My Repositories'),
      el('p', 'Track GitHub repositories in owner/repo format for your personal workspace.'),
    )
    reposHead.append(reposHeadText)

    const repoForm = el('form', undefined, 'vf-ud-repo-form') as HTMLFormElement
    repoForm.noValidate = true
    const repoInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    repoInput.type = 'text'
    repoInput.name = 'full_name'
    repoInput.placeholder = 'owner/repo'
    repoInput.setAttribute('aria-label', 'Repository owner/repo')
    const branchInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    branchInput.type = 'text'
    branchInput.name = 'default_branch'
    branchInput.value = 'main'
    branchInput.placeholder = 'main'
    branchInput.setAttribute('aria-label', 'Default branch')
    const addRepoBtn = el('button', busyRepo ? 'Adding…' : 'Add Repo', 'vf-ud-btn vf-ud-btn-primary') as HTMLButtonElement
    addRepoBtn.type = 'submit'
    addRepoBtn.disabled = busyRepo
    repoForm.append(repoInput, branchInput, addRepoBtn)
    repoForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        if (busyRepo) return
        const fullName = repoInput.value.trim()
        const defaultBranch = branchInput.value.trim() || 'main'
        if (!isValidRepoFullName(fullName)) {
          repoFeedback = { tone: 'error', message: 'Enter a repository in owner/repo format (e.g. veriforgeai/veriforge).' }
          renderDashboard()
          return
        }
        busyRepo = true
        repoFeedback = null
        renderDashboard()
        void addUserRepository(
          { full_name: fullName, default_branch: defaultBranch, auto_review: true },
          { fetchImpl: options.fetchImpl, signal },
        )
          .then(() => {
            if (signal.aborted) return
            busyRepo = false
            repoFeedback = { tone: 'ok', message: `Added ${fullName} to your workspace.` }
            return loadDashboard(true)
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            busyRepo = false
            repoFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not add repository.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )

    reposPanel.append(reposHead, repoForm)
    if (repoFeedback) {
      const fb = el('div', repoFeedback.message, `vf-ud-feedback is-${repoFeedback.tone}`)
      fb.setAttribute('role', repoFeedback.tone === 'error' ? 'alert' : 'status')
      reposPanel.append(fb)
    }

    if (payload.repositories.length === 0) {
      reposPanel.append(
        el(
          'div',
          'No repositories tracked yet. Add an owner/repo above to track it in your personal dashboard.',
          'vf-ud-empty',
        ),
      )
    } else {
      const repoList = el('div', undefined, 'vf-ud-list')
      for (const repo of payload.repositories) {
        repoList.append(buildRepoRow(repo, rSignal))
      }
      reposPanel.append(repoList)
    }

    // Workspace Preferences Panel
    const prefsPanel = el('section', undefined, 'vf-ud-panel')
    prefsPanel.setAttribute('aria-label', 'Workspace preferences')
    const prefsHead = el('div', undefined, 'vf-ud-panel-head')
    const prefsHeadText = el('div')
    prefsHeadText.append(
      el('h2', 'Workspace Preferences'),
      el('p', 'Customize your display profile, plan tier, and alert thresholds.'),
    )
    prefsHead.append(prefsHeadText)

    const prefsForm = el('form', undefined, 'vf-ud-prefs-form') as HTMLFormElement

    const nameField = el('div', undefined, 'vf-auth-field')
    const nameLabel = el('label', 'Display name', 'vf-auth-label') as HTMLLabelElement
    nameLabel.htmlFor = 'vf-ud-display-name'
    const nameInput = el('input', undefined, 'vf-ud-input') as HTMLInputElement
    nameInput.id = 'vf-ud-display-name'
    nameInput.name = 'display_name'
    nameInput.type = 'text'
    nameInput.value = payload.user.display_name
    nameField.append(nameLabel, nameInput)

    const planField = el('div', undefined, 'vf-auth-field')
    const planLabel = el('label', 'Plan tier', 'vf-auth-label') as HTMLLabelElement
    planLabel.htmlFor = 'vf-ud-plan'
    const planSelect = el('select', undefined, 'vf-ud-select') as HTMLSelectElement
    planSelect.id = 'vf-ud-plan'
    planSelect.name = 'plan'
    for (const [val, label] of [
      ['free', 'Free ($0)'],
      ['pro', 'Pro ($15/seat/mo)'],
      ['team', 'Team ($49/team/mo)'],
    ] as const) {
      const opt = el('option', label) as HTMLOptionElement
      opt.value = val
      if (payload.user.plan === val) opt.selected = true
      planSelect.append(opt)
    }
    planSelect.value = payload.user.plan
    planField.append(planLabel, planSelect)

    const sevField = el('div', undefined, 'vf-auth-field')
    const sevLabel = el('label', 'Severity threshold', 'vf-auth-label') as HTMLLabelElement
    sevLabel.htmlFor = 'vf-ud-severity'
    const sevSelect = el('select', undefined, 'vf-ud-select') as HTMLSelectElement
    sevSelect.id = 'vf-ud-severity'
    sevSelect.name = 'severity_threshold'
    for (const [val, label] of [
      ['low', 'Low & above'],
      ['medium', 'Medium & above'],
      ['high', 'High & Critical'],
      ['critical', 'Critical only'],
    ] as const) {
      const opt = el('option', label) as HTMLOptionElement
      opt.value = val
      if (payload.preferences.severity_threshold === val) opt.selected = true
      sevSelect.append(opt)
    }
    sevSelect.value = payload.preferences.severity_threshold
    sevField.append(sevLabel, sevSelect)

    const autoRow = el('label', undefined, 'vf-ud-toggle-row') as HTMLLabelElement
    const autoCheck = el('input') as HTMLInputElement
    autoCheck.type = 'checkbox'
    autoCheck.name = 'auto_review_prs'
    autoCheck.checked = payload.preferences.auto_review_prs
    autoRow.append(el('span', 'Auto-review incoming pull requests'), autoCheck)

    const digestRow = el('label', undefined, 'vf-ud-toggle-row') as HTMLLabelElement
    const digestCheck = el('input') as HTMLInputElement
    digestCheck.type = 'checkbox'
    digestCheck.name = 'email_digest'
    digestCheck.checked = payload.preferences.email_digest
    digestRow.append(el('span', 'Weekly findings email digest'), digestCheck)

    const savePrefsBtn = el(
      'button',
      busyPrefs ? 'Saving preferences…' : 'Save Preferences',
      'vf-ud-btn vf-ud-btn-primary',
    ) as HTMLButtonElement
    savePrefsBtn.type = 'submit'
    savePrefsBtn.disabled = busyPrefs

    prefsForm.append(nameField, planField, sevField, autoRow, digestRow, savePrefsBtn)
    prefsForm.addEventListener(
      'submit',
      (event) => {
        event.preventDefault()
        if (busyPrefs) return
        const nextName = nameInput.value.trim()
        const nextPlan: AuthPlan = normalizePlan(planSelect.value)
        const nextSeverity: SeverityThreshold = normalizeSeverityThreshold(sevSelect.value)
        busyPrefs = true
        prefsFeedback = null
        renderDashboard()

        void updateUserPreferences(
          {
            ...(nextName ? { display_name: nextName } : {}),
            plan: nextPlan,
            preferences: {
              severity_threshold: nextSeverity,
              auto_review_prs: autoCheck.checked,
              email_digest: digestCheck.checked,
            },
          },
          { fetchImpl: options.fetchImpl, signal },
        )
          .then((updated) => {
            if (signal.aborted) return
            busyPrefs = false
            if (data) {
              data = {
                ...data,
                user: updated.user,
                preferences: updated.preferences,
              }
            }
            prefsFeedback = { tone: 'ok', message: 'Preferences saved to your isolated workspace.' }
            options.onUserUpdated?.()
            renderDashboard()
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            busyPrefs = false
            prefsFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not save preferences.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )

    prefsPanel.append(prefsHead, prefsForm)
    if (prefsFeedback) {
      const fb = el('div', prefsFeedback.message, `vf-ud-feedback is-${prefsFeedback.tone}`)
      fb.setAttribute('role', prefsFeedback.tone === 'error' ? 'alert' : 'status')
      prefsPanel.append(fb)
    }

    rightStack.append(reposPanel, prefsPanel)
    grid.append(reviewsPanel, rightStack)

    root.append(header, kpis, launcherPanel, grid)
    container.replaceChildren(root)
  }

  function buildReviewRow(review: UserReviewRecord, rSignal: AbortSignal): HTMLElement {
    const item = el('article', undefined, 'vf-ud-item')
    item.dataset.reviewJobId = review.job_id

    const main = el('div', undefined, 'vf-ud-item-main')
    const titleLabel =
      review.pull_request !== undefined
        ? `${review.repository} · PR #${review.pull_request}`
        : review.repository
    main.append(el('span', titleLabel, 'vf-ud-item-title'))

    const meta = el('div', undefined, 'vf-ud-item-meta')
    meta.append(
      el('span', review.status, statusPillClass(review.status)),
      el('span', `${review.findings_count} findings · ${review.high_critical_count} high/crit`),
      el('span', review.mode.toUpperCase()),
      el('span', formatDate(review.recorded_at)),
    )
    main.append(meta)

    const actions = el('div', undefined, 'vf-ud-item-actions')
    if (isSafeHttpsGitHubUrl(review.pull_request_url)) {
      const prUrl = review.pull_request_url
      const rerunBtn = el('button', 'Re-run', 'vf-ud-btn') as HTMLButtonElement
      rerunBtn.type = 'button'
      rerunBtn.addEventListener(
        'click',
        () => {
          options.onNavigate?.(`/review?pr=${encodeURIComponent(prUrl)}`)
        },
        { signal: rSignal },
      )
      actions.append(rerunBtn)
    }

    const delBtn = el(
      'button',
      deletingReviewId === review.job_id ? 'Deleting…' : 'Delete',
      'vf-ud-btn vf-ud-btn-danger',
    ) as HTMLButtonElement
    delBtn.type = 'button'
    delBtn.dataset.deleteReview = review.job_id
    delBtn.disabled = deletingReviewId === review.job_id
    delBtn.addEventListener(
      'click',
      () => {
        if (deletingReviewId) return
        deletingReviewId = review.job_id
        reviewFeedback = null
        renderDashboard()
        void deleteUserReview(review.job_id, { fetchImpl: options.fetchImpl, signal })
          .then(() => {
            if (signal.aborted) return
            deletingReviewId = null
            reviewFeedback = { tone: 'ok', message: 'Review removed from your dashboard.' }
            return loadDashboard(true)
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            deletingReviewId = null
            reviewFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not delete review.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )
    actions.append(delBtn)

    item.append(main, actions)
    return item
  }

  function buildRepoRow(repo: UserRepository, rSignal: AbortSignal): HTMLElement {
    const item = el('article', undefined, 'vf-ud-item')
    item.dataset.repoId = repo.id

    const main = el('div', undefined, 'vf-ud-item-main')
    main.append(el('span', repo.full_name, 'vf-ud-item-title'))
    const meta = el('div', undefined, 'vf-ud-item-meta')
    meta.append(
      el('span', `branch: ${repo.default_branch}`),
      el('span', repo.auto_review ? 'Auto-review ON' : 'Manual review'),
    )
    main.append(meta)

    const actions = el('div', undefined, 'vf-ud-item-actions')
    const delBtn = el(
      'button',
      deletingRepoId === repo.id ? 'Removing…' : 'Remove',
      'vf-ud-btn vf-ud-btn-danger',
    ) as HTMLButtonElement
    delBtn.type = 'button'
    delBtn.dataset.deleteRepo = repo.id
    delBtn.disabled = deletingRepoId === repo.id
    delBtn.addEventListener(
      'click',
      () => {
        if (deletingRepoId) return
        deletingRepoId = repo.id
        repoFeedback = null
        renderDashboard()
        void deleteUserRepository(repo.id, { fetchImpl: options.fetchImpl, signal })
          .then(() => {
            if (signal.aborted) return
            deletingRepoId = null
            repoFeedback = { tone: 'ok', message: `Removed ${repo.full_name}.` }
            return loadDashboard(true)
          })
          .catch((error: unknown) => {
            if (signal.aborted) return
            deletingRepoId = null
            repoFeedback = {
              tone: 'error',
              message: error instanceof AuthApiError ? error.message : 'Could not remove repository.',
            }
            renderDashboard()
          })
      },
      { signal: rSignal },
    )
    actions.append(delBtn)

    item.append(main, actions)
    return item
  }

  async function loadDashboard(silent = false): Promise<void> {
    if (signal.aborted) return
    if (!silent) renderLoading()
    try {
      const payload = await fetchMyDashboard({ fetchImpl: options.fetchImpl, signal })
      if (signal.aborted) return
      data = payload
      renderDashboard()
    } catch (error) {
      if (signal.aborted) return
      if (error instanceof AuthApiError && error.status === 401 && options.onUnauthorized) {
        options.onUnauthorized()
        return
      }
      renderLoadError(error)
    }
  }

  void loadDashboard()

  return () => {
    controller.abort()
    renderController?.abort()
  }
}
