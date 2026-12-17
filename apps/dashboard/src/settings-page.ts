import { GITHUB_APP_INSTALL_URL } from './app-shell'
import {
  AuthApiError,
  changeAccountPassword,
  deleteAccount,
  exportAccountData,
  fetchAuthMe,
  fetchMyDashboard,
  getCachedAuthUser,
  getCachedHasPassword,
  normalizePlan,
  normalizeSeverityThreshold,
  planDisplayLabel,
  sanitizeGitHubLogin,
  subscribeAuthState,
  updateUserPreferences,
  userInitials,
  validateNewPasswordPair,
  type AuthUser,
  type SeverityThreshold,
  type UserPreferences,
} from './auth-client'
import { HEALTH_PROBE_TIMEOUT_MS, probeServiceHealth, type HealthCheckState } from './health'
import { GITHUB_REPO_URL, INSTALL_COMMANDS, PRICING_FACTS } from './site-config'
import { showToast } from './toast'

export { HEALTH_PROBE_TIMEOUT_MS, probeServiceHealth, type HealthCheckState }

export type CapabilityRow = Readonly<{
  feature: string
  status: 'live' | 'auth-required' | 'unavailable'
  statusLabel: string
  backing: string
}>

export const CAPABILITY_MATRIX: readonly CapabilityRow[] = [
  {
    feature: 'Public GitHub PR & unified diff review',
    status: 'live',
    statusLabel: 'Live',
    backing: 'POST /v1/open/reviews + citation verification (30 reviews/hr/IP default)',
  },
  {
    feature: 'GitHub App automated PR comments',
    status: 'live',
    statusLabel: 'Live',
    backing: 'veriforge-code-review webhook (POST /v1/webhooks/github-app, 20 reviews/hr/installation)',
  },
  {
    feature: 'Coding Agent turns (plan, edits, diff preview)',
    status: 'live',
    statusLabel: 'Live',
    backing: 'POST /v1/open/coding/turns with browser-memory apply/discard',
  },
  {
    feature: 'Isolated E2B cloud sandbox execution',
    status: 'live',
    statusLabel: 'Live',
    backing: 'POST /v1/open/coding/run (Python .py and Node .js/.mjs, 10s timeout, no internet)',
  },
  {
    feature: 'OSV dependency check & runtime security scan',
    status: 'live',
    statusLabel: 'Live',
    backing: 'Client-side manifest parser + api.osv.dev queries + 9 deterministic runtime rules',
  },
  {
    feature: 'CLI, TypeScript SDK & stdio MCP server',
    status: 'live',
    statusLabel: 'Live',
    backing: '@sieralabsveriforge/cli, @sieralabsveriforge/sdk, @sieralabsveriforge/mcp (v0.1.0)',
  },
  {
    feature: 'Missed-findings comparison & Bug Bank adjudication',
    status: 'auth-required',
    statusLabel: 'Operator token',
    backing: 'GET /v1/missed-findings + POST adjudicate/export (owner/operator bearer token)',
  },
  {
    feature: 'User accounts, OAuth login, org billing, Slack bot',
    status: 'unavailable',
    statusLabel: 'Not available',
    backing: 'Veriforge open access is stateless today; self-host from GitHub for private deployments',
  },
] as const

export type MountSettingsPageOptions = Readonly<{
  onNavigate?: (path: string) => void
  onAccountDeleted?: () => void
  onUserUpdated?: () => void
  fetchImpl?: typeof fetch
  initialUser?: AuthUser | null
  initialHasPassword?: boolean
  initialPreferences?: UserPreferences
  triggerDownload?: (filename: string, text: string, contentType: string) => boolean | void
}>

const DEFAULT_PREFERENCES: UserPreferences = {
  severity_threshold: 'medium',
  auto_review_prs: true,
  email_digest: false,
}

const MAX_DISPLAY_NAME_RUNES = 64

function normalizeUserPreferences(
  raw: Partial<UserPreferences> | null | undefined,
): UserPreferences {
  return {
    severity_threshold: normalizeSeverityThreshold(raw?.severity_threshold),
    auto_review_prs:
      typeof raw?.auto_review_prs === 'boolean'
        ? raw.auto_review_prs
        : DEFAULT_PREFERENCES.auto_review_prs,
    email_digest:
      typeof raw?.email_digest === 'boolean'
        ? raw.email_digest
        : DEFAULT_PREFERENCES.email_digest,
  }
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

function copyableCommandRow(label: string, command: string, signal: AbortSignal): HTMLElement {
  const wrap = el('div', undefined, 'vf-settings-cmd')
  const head = el('div', undefined, 'vf-settings-cmd-head')
  head.append(el('span', label, 'vf-settings-cmd-label'))

  const copyBtn = el('button', 'Copy', 'secondary-button vf-settings-copy-btn') as HTMLButtonElement
  copyBtn.type = 'button'
  copyBtn.setAttribute('aria-label', `Copy ${label} command`)
  let resetCopyTimer: number | undefined
  signal.addEventListener(
    'abort',
    () => {
      if (resetCopyTimer !== undefined && typeof window !== 'undefined') {
        window.clearTimeout(resetCopyTimer)
        resetCopyTimer = undefined
      }
    },
    { once: true },
  )
  copyBtn.addEventListener(
    'click',
    () => {
      void (async () => {
        try {
          if (navigator.clipboard?.writeText) {
            await navigator.clipboard.writeText(command)
            if (signal.aborted) return
            copyBtn.textContent = 'Copied'
            showToast(`${label} command copied`, 'ok')
            if (resetCopyTimer !== undefined) {
              window.clearTimeout(resetCopyTimer)
            }
            resetCopyTimer = window.setTimeout(() => {
              resetCopyTimer = undefined
              if (!signal.aborted) copyBtn.textContent = 'Copy'
            }, 1800)
            return
          }
        } catch {
          // Fallback below
        }
        if (signal.aborted) return
        copyBtn.textContent = 'Select text'
        showToast('Clipboard unavailable — select text to copy', 'error')
      })()
    },
    { signal },
  )
  head.append(copyBtn)

  const pre = el('pre', command, 'vf-settings-pre')
  wrap.append(head, pre)
  return wrap
}

function formatCheckedTime(iso: string): string {
  const parsed = new Date(iso)
  if (Number.isNaN(parsed.valueOf())) return iso
  return new Intl.DateTimeFormat('en', { timeStyle: 'medium' }).format(parsed)
}

function formatByteSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 1024) {
    return `${Math.max(0, Math.round(bytes))} B`
  }
  if (bytes < 1024 * 1024) {
    return `${(bytes / 1024).toFixed(1)} KB`
  }
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

function formatSettingsError(error: unknown, fallback: string): string {
  if (error instanceof AuthApiError && error.message.trim()) {
    return error.message.trim()
  }
  if (error instanceof Error && error.message.trim()) {
    return error.message.trim()
  }
  return fallback
}

export function triggerFileDownload(filename: string, text: string, contentType: string): boolean {
  if (
    typeof document === 'undefined' ||
    typeof Blob === 'undefined' ||
    typeof URL === 'undefined' ||
    typeof URL.createObjectURL !== 'function'
  ) {
    return false
  }
  const blob = new Blob([text], { type: contentType || 'application/json; charset=utf-8' })
  const objectUrl = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = objectUrl
  link.download = filename
  link.style.display = 'none'
  const parent = document.body
  if (!parent || typeof parent.appendChild !== 'function') {
    if (typeof URL.revokeObjectURL === 'function') {
      URL.revokeObjectURL(objectUrl)
    }
    return false
  }
  parent.appendChild(link)
  try {
    link.click()
    return true
  } finally {
    if (typeof link.remove === 'function') {
      link.remove()
    } else if (parent && typeof parent.removeChild === 'function' && link.parentNode === parent) {
      parent.removeChild(link)
    }
    if (typeof URL.revokeObjectURL === 'function') {
      if (typeof window !== 'undefined' && typeof window.setTimeout === 'function') {
        window.setTimeout(() => URL.revokeObjectURL(objectUrl), 1000)
      } else {
        URL.revokeObjectURL(objectUrl)
      }
    }
  }
}

export function emailsMatchForDeletion(typedEmail: string, accountEmail: string): boolean {
  const normalizedTyped = typedEmail.trim().toLowerCase()
  const normalizedAccount = accountEmail.trim().toLowerCase()
  return Boolean(normalizedAccount) && normalizedTyped === normalizedAccount
}

export function mountSettingsPage(
  root: HTMLElement,
  options: MountSettingsPageOptions = {},
): () => void {
  installSettingsStyle()

  const controller = new AbortController()
  const { signal } = controller
  const fetchFn = options.fetchImpl ?? (typeof fetch === 'function' ? fetch : undefined)
  const downloadFn = options.triggerDownload ?? triggerFileDownload

  const cachedUser = getCachedAuthUser()
  let currentUser: AuthUser | null =
    options.initialUser !== undefined ? options.initialUser : cachedUser
  let hasPassword: boolean | undefined =
    options.initialHasPassword !== undefined
      ? options.initialHasPassword
      : currentUser && cachedUser && currentUser.id === cachedUser.id
        ? getCachedHasPassword()
        : undefined
  let hydratingPasswordStatus =
    options.initialHasPassword === undefined &&
    currentUser !== null &&
    hasPassword === undefined &&
    Boolean(fetchFn)
  let passwordSubmitting = false
  let exportingData = false
  let deletingAccount = false
  let prefsSubmitting = false
  let prefsLoadEpoch = 0
  let prefsAccountEpoch = 0
  let prefsHydrated = Boolean(options.initialPreferences)
  let prefsHydratedUserId: string | null =
    options.initialPreferences && currentUser ? currentUser.id : null
  let prefsHydratingUserId: string | null = null
  let prefsRequestController: AbortController | null = null
  let serverPrefs: UserPreferences = options.initialPreferences
    ? normalizeUserPreferences(options.initialPreferences)
    : DEFAULT_PREFERENCES
  type PrefsDraft = {
    displayName?: string
    severityThreshold?: SeverityThreshold
    autoReviewPrs?: boolean
    emailDigest?: boolean
  }
  let prefsDraft: PrefsDraft = {}
  let prefsDraftRevision = 0

  signal.addEventListener(
    'abort',
    () => {
      prefsRequestController?.abort()
    },
    { once: true },
  )

  const wrapper = el('div', undefined, 'shell vf-settings-page')

  const header = el('header', undefined, 'page-header')
  header.append(
    el('p', 'ORGANIZATION / GENERAL & SECURITY'),
    el('h1', 'General & Security'),
    el(
      'p',
      'Manage your identity, workspace preferences, password security, GitHub App and CLI/MCP setup, workspace exports, and account lifecycle.',
    ),
  )

  // --- Account Security & Data Controls Rows (horizontal hairline-divided console) ---
  const accountSection = el('div', undefined, 'vf-settings-account-section')

  // Row 1: Identity & Connected Accounts
  const identityRow = el('section', undefined, 'vf-settings-row vf-settings-card')
  identityRow.dataset.settingsSection = 'identity'
  const identityLabelCol = el('div', undefined, 'vf-settings-row-label')
  const identityHead = el('div', undefined, 'vf-settings-card-head')
  const identityTitle = el('h2', 'Identity & Connected Accounts')
  const planBadge = el('span', 'Free', 'badge status-completed')
  identityHead.append(identityTitle, planBadge)
  const identityNote = el(
    'p',
    'Your Veriforge workspace is isolated to this account. Review history, tracked repositories, and preferences stay scoped to your personal tenant.',
    'muted',
  )
  identityLabelCol.append(identityHead, identityNote)

  const identityControlCol = el('div', undefined, 'vf-settings-row-control')
  const identityProfile = el('div', undefined, 'vf-settings-identity-row')
  const avatarBadge = el('span', 'VF', 'vf-settings-avatar')
  avatarBadge.setAttribute('aria-hidden', 'true')
  const identityMeta = el('div', undefined, 'vf-settings-identity-meta')
  const identityName = el('strong', '', 'vf-settings-identity-name')
  const identityEmail = el('span', '', 'vf-settings-identity-email')
  const identitySlug = el('span', '', 'vf-settings-meta')
  identityMeta.append(identityName, identityEmail, identitySlug)
  identityProfile.append(avatarBadge, identityMeta)

  const identityBadges = el('div', undefined, 'vf-settings-badge-row')
  const providerBadge = el('span', '', 'badge vf-settings-provider-badge')
  providerBadge.dataset.badgeKind = 'auth-provider'
  const passwordStatusBadge = el('span', '', 'badge vf-settings-password-badge')
  passwordStatusBadge.dataset.badgeKind = 'password-status'
  identityBadges.append(providerBadge, passwordStatusBadge)

  identityControlCol.append(identityProfile, identityBadges)
  identityRow.append(identityLabelCol, identityControlCol)

  // Row 2: Workspace Preferences
  const prefsRow = el('section', undefined, 'vf-settings-row vf-settings-card')
  prefsRow.dataset.settingsSection = 'preferences'
  const prefsLabelCol = el('div', undefined, 'vf-settings-row-label')
  const prefsHead = el('div', undefined, 'vf-settings-card-head')
  prefsHead.append(el('h2', 'Workspace Preferences'))
  const prefsDesc = el(
    'p',
    'Customize your display profile, default finding severity threshold, and automated review notifications.',
    'muted',
  )
  prefsLabelCol.append(prefsHead, prefsDesc)

  const prefsControlCol = el('div', undefined, 'vf-settings-row-control')
  const prefsFeedback = el('div', undefined, 'vf-settings-banner')
  prefsFeedback.hidden = true

  const prefsForm = el('form', undefined, 'vf-settings-form vf-settings-prefs-form') as HTMLFormElement
  prefsForm.noValidate = true
  prefsForm.dataset.formKind = 'workspace-preferences'

  const prefsNameField = el('div', undefined, 'vf-settings-field')
  const prefsNameLabel = el('label', 'Display name', 'vf-settings-label') as HTMLLabelElement
  prefsNameLabel.htmlFor = 'vf-settings-display-name'
  prefsNameLabel.append(el('span', 'Shown in workspace header & activity', 'vf-settings-label-hint'))
  const prefsNameInput = el('input', undefined, 'vf-settings-input') as HTMLInputElement
  prefsNameInput.id = 'vf-settings-display-name'
  prefsNameInput.name = 'display_name'
  prefsNameInput.type = 'text'
  prefsNameInput.placeholder = 'Your display name'
  prefsNameField.append(prefsNameLabel, prefsNameInput)

  const prefsSevField = el('div', undefined, 'vf-settings-field')
  const prefsSevLabel = el('label', 'Severity threshold', 'vf-settings-label') as HTMLLabelElement
  prefsSevLabel.htmlFor = 'vf-settings-severity'
  prefsSevLabel.append(el('span', 'Minimum finding severity highlighted', 'vf-settings-label-hint'))
  const prefsSevSelect = el('select', undefined, 'vf-settings-input vf-settings-select') as HTMLSelectElement
  prefsSevSelect.id = 'vf-settings-severity'
  prefsSevSelect.name = 'severity_threshold'
  for (const [val, label] of [
    ['low', 'Low & above'],
    ['medium', 'Medium & above'],
    ['high', 'High & Critical'],
    ['critical', 'Critical only'],
  ] as const) {
    const opt = el('option', label) as HTMLOptionElement
    opt.value = val
    prefsSevSelect.append(opt)
  }
  prefsSevField.append(prefsSevLabel, prefsSevSelect)

  const prefsList = el('div', undefined, 'vf-settings-pref-list')

  const prefsBillingRow = el('div', undefined, 'vf-settings-pref-row vf-settings-billing-row')
  const prefsBillingLabel = el('div', undefined, 'vf-settings-pref-label')
  const prefsPlanDesc = el('span', undefined, 'vf-settings-pref-desc')
  const prefsPlanValue = el('strong', 'Free')
  prefsPlanValue.dataset.prefsPlanLabel = 'true'
  prefsPlanDesc.append(document.createTextNode('Current plan: '), prefsPlanValue)
  prefsBillingLabel.append(el('span', 'Plan & billing', 'vf-settings-pref-title'), prefsPlanDesc)
  const prefsBillingControl = el('div', undefined, 'vf-settings-pref-control')
  const manageBillingLink = el(
    'a',
    'Manage plan & billing →',
    'vf-settings-inline-link',
  ) as HTMLAnchorElement
  manageBillingLink.href = '/settings/billing'
  manageBillingLink.dataset.action = 'manage-billing'
  manageBillingLink.addEventListener(
    'click',
    (evt) => {
      const mouseEvt = evt as MouseEvent
      if (
        mouseEvt.metaKey ||
        mouseEvt.ctrlKey ||
        mouseEvt.shiftKey ||
        mouseEvt.altKey ||
        (typeof mouseEvt.button === 'number' && mouseEvt.button !== 0)
      ) {
        return
      }
      if (!options.onNavigate) return
      evt.preventDefault()
      options.onNavigate('/settings/billing')
    },
    { signal },
  )
  prefsBillingControl.append(manageBillingLink)
  prefsBillingRow.append(prefsBillingLabel, prefsBillingControl)

  const prefsAutoRow = el('label', undefined, 'vf-settings-pref-row vf-settings-toggle-row') as HTMLLabelElement
  prefsAutoRow.htmlFor = 'vf-settings-auto-review'
  const prefsAutoLabel = el('span', undefined, 'vf-settings-pref-label')
  prefsAutoLabel.append(
    el('span', 'Auto-review incoming PRs', 'vf-settings-pref-title'),
    el('span', 'Trigger verified reviews automatically when pull requests open.', 'vf-settings-pref-desc'),
  )
  const prefsAutoControl = el('span', undefined, 'vf-settings-pref-control')
  const prefsAutoState = el('span', 'Enabled', 'vf-settings-toggle-state')
  const prefsAutoCheck = el('input') as HTMLInputElement
  prefsAutoCheck.id = 'vf-settings-auto-review'
  prefsAutoCheck.type = 'checkbox'
  prefsAutoCheck.name = 'auto_review_prs'
  prefsAutoControl.append(prefsAutoState, prefsAutoCheck)
  prefsAutoRow.append(prefsAutoLabel, prefsAutoControl)

  const prefsDigestRow = el('label', undefined, 'vf-settings-pref-row vf-settings-toggle-row') as HTMLLabelElement
  prefsDigestRow.htmlFor = 'vf-settings-email-digest'
  const prefsDigestLabel = el('span', undefined, 'vf-settings-pref-label')
  prefsDigestLabel.append(
    el('span', 'Weekly findings email digest', 'vf-settings-pref-title'),
    el('span', 'Receive a weekly summary of verified findings across tracked repos.', 'vf-settings-pref-desc'),
  )
  const prefsDigestControl = el('span', undefined, 'vf-settings-pref-control')
  const prefsDigestState = el('span', 'Disabled', 'vf-settings-toggle-state')
  const prefsDigestCheck = el('input') as HTMLInputElement
  prefsDigestCheck.id = 'vf-settings-email-digest'
  prefsDigestCheck.type = 'checkbox'
  prefsDigestCheck.name = 'email_digest'
  prefsDigestControl.append(prefsDigestState, prefsDigestCheck)
  prefsDigestRow.append(prefsDigestLabel, prefsDigestControl)

  prefsList.append(prefsBillingRow, prefsAutoRow, prefsDigestRow)

  const prefsActions = el('div', undefined, 'vf-settings-actions')
  const prefsSubmitBtn = el('button', 'Save Preferences', 'primary-button') as HTMLButtonElement
  prefsSubmitBtn.type = 'submit'
  prefsSubmitBtn.dataset.action = 'save-preferences'
  prefsActions.append(prefsSubmitBtn)

  prefsForm.append(prefsNameField, prefsSevField, prefsList, prefsActions)
  prefsControlCol.append(prefsFeedback, prefsForm)
  prefsRow.append(prefsLabelCol, prefsControlCol)

  // Row 3: Password Security
  const passwordRow = el('section', undefined, 'vf-settings-row vf-settings-card')
  passwordRow.dataset.settingsSection = 'password'
  const passwordLabelCol = el('div', undefined, 'vf-settings-row-label')
  const passwordHead = el('div', undefined, 'vf-settings-card-head')
  const passwordHeading = el('h2', 'Password Security')
  const passwordModeBadge = el('span', 'Protected', 'badge status-completed')
  passwordHead.append(passwordHeading, passwordModeBadge)
  const passwordSubtitle = el('p', '', 'muted')
  passwordLabelCol.append(passwordHead, passwordSubtitle)

  const passwordControlCol = el('div', undefined, 'vf-settings-row-control')
  const passwordFeedback = el('div', undefined, 'vf-settings-banner')
  passwordFeedback.hidden = true

  const passwordForm = el('form', undefined, 'vf-settings-form') as HTMLFormElement
  passwordForm.noValidate = true
  passwordForm.dataset.formKind = 'password-security'

  const currentPwField = el('div', undefined, 'vf-settings-field')
  const currentPwLabel = el('label', 'Current password', 'vf-settings-label') as HTMLLabelElement
  currentPwLabel.htmlFor = 'vf-settings-current-password'
  const currentPwInput = el('input', undefined, 'vf-settings-input') as HTMLInputElement
  currentPwInput.id = 'vf-settings-current-password'
  currentPwInput.name = 'current_password'
  currentPwInput.type = 'password'
  currentPwInput.placeholder = '••••••••'
  currentPwInput.autocomplete = 'current-password'
  currentPwField.append(currentPwLabel, currentPwInput)

  const newPwField = el('div', undefined, 'vf-settings-field')
  const newPwLabel = el('label', 'New password', 'vf-settings-label') as HTMLLabelElement
  newPwLabel.htmlFor = 'vf-settings-new-password'
  newPwLabel.append(el('span', 'Min 8 characters', 'vf-settings-label-hint'))
  const newPwInput = el('input', undefined, 'vf-settings-input') as HTMLInputElement
  newPwInput.id = 'vf-settings-new-password'
  newPwInput.name = 'new_password'
  newPwInput.type = 'password'
  newPwInput.required = true
  newPwInput.placeholder = '••••••••'
  newPwInput.autocomplete = 'new-password'
  newPwField.append(newPwLabel, newPwInput)

  const confirmPwField = el('div', undefined, 'vf-settings-field')
  const confirmPwLabel = el('label', 'Confirm new password', 'vf-settings-label') as HTMLLabelElement
  confirmPwLabel.htmlFor = 'vf-settings-confirm-password'
  const confirmPwInput = el('input', undefined, 'vf-settings-input') as HTMLInputElement
  confirmPwInput.id = 'vf-settings-confirm-password'
  confirmPwInput.name = 'confirm_password'
  confirmPwInput.type = 'password'
  confirmPwInput.required = true
  confirmPwInput.placeholder = '••••••••'
  confirmPwInput.autocomplete = 'new-password'
  confirmPwField.append(confirmPwLabel, confirmPwInput)

  const passwordActions = el('div', undefined, 'vf-settings-actions')
  const passwordSubmitBtn = el('button', 'Update Password', 'primary-button') as HTMLButtonElement
  passwordSubmitBtn.type = 'submit'
  passwordSubmitBtn.dataset.action = 'submit-password'
  passwordActions.append(passwordSubmitBtn)

  passwordForm.append(currentPwField, newPwField, confirmPwField, passwordActions)
  passwordControlCol.append(passwordFeedback, passwordForm)
  passwordRow.append(passwordLabelCol, passwordControlCol)

  // Row 3: Export Data
  const exportRow = el('section', undefined, 'vf-settings-row vf-settings-card')
  exportRow.dataset.settingsSection = 'export'
  const exportLabelCol = el('div', undefined, 'vf-settings-row-label')
  const exportHead = el('div', undefined, 'vf-settings-card-head')
  exportHead.append(el('h2', 'Export Data'), el('span', 'JSON Snapshot', 'badge severity-info'))
  const exportCopy = el(
    'p',
    'Download a portable JSON archive of your Veriforge account profile, preferences, tracked repositories, review history, and isolated workspace records.',
    'muted',
  )
  exportLabelCol.append(exportHead, exportCopy)

  const exportControlCol = el('div', undefined, 'vf-settings-row-control')
  const exportMeta = el(
    'p',
    'Endpoint: GET /v1/me/account/export · Output file: veriforge-account-export.json',
    'vf-settings-meta',
  )
  const exportFeedback = el('div', undefined, 'vf-settings-banner')
  exportFeedback.hidden = true

  const exportActions = el('div', undefined, 'vf-settings-actions')
  const exportBtn = el(
    'button',
    'Download Workspace Export (.json)',
    'secondary-button',
  ) as HTMLButtonElement
  exportBtn.type = 'button'
  exportBtn.dataset.action = 'export-account'
  exportActions.append(exportBtn)
  exportControlCol.append(exportMeta, exportFeedback, exportActions)
  exportRow.append(exportLabelCol, exportControlCol)

  // Row 4: Danger Zone — Delete Account
  const dangerRow = el('section', undefined, 'vf-settings-row vf-settings-card vf-settings-danger-card')
  dangerRow.dataset.settingsSection = 'danger-zone'
  const dangerLabelCol = el('div', undefined, 'vf-settings-row-label')
  const dangerHead = el('div', undefined, 'vf-settings-card-head')
  dangerHead.append(
    el('h2', 'Danger Zone — Delete Account'),
    el('span', 'Irreversible', 'badge status-failed'),
  )
  const dangerCopy = el(
    'p',
    'Permanently delete your Veriforge account, revoke all active sessions and personal API keys, and erase your isolated personal workspace data. This action cannot be undone.',
    'muted',
  )
  dangerLabelCol.append(dangerHead, dangerCopy)

  const dangerControlCol = el('div', undefined, 'vf-settings-row-control')
  const dangerFeedback = el('div', undefined, 'vf-settings-banner')
  dangerFeedback.hidden = true

  const deleteForm = el('form', undefined, 'vf-settings-form') as HTMLFormElement
  deleteForm.noValidate = true
  deleteForm.dataset.formKind = 'delete-account'

  const deleteField = el('div', undefined, 'vf-settings-field')
  const deleteLabel = el('label', 'Confirm your account email', 'vf-settings-label') as HTMLLabelElement
  deleteLabel.htmlFor = 'vf-settings-delete-email'
  const deleteHint = el('span', '', 'vf-settings-label-hint')
  deleteLabel.append(deleteHint)
  const deleteEmailInput = el('input', undefined, 'vf-settings-input') as HTMLInputElement
  deleteEmailInput.id = 'vf-settings-delete-email'
  deleteEmailInput.name = 'confirm_email'
  deleteEmailInput.type = 'email'
  deleteEmailInput.autocomplete = 'off'
  deleteEmailInput.placeholder = 'Type your exact account email'
  deleteField.append(deleteLabel, deleteEmailInput)

  const dangerActions = el('div', undefined, 'vf-settings-actions')
  const deleteBtn = el(
    'button',
    'Delete Account Permanently',
    'vf-settings-danger-btn',
  ) as HTMLButtonElement
  deleteBtn.type = 'submit'
  deleteBtn.disabled = true
  deleteBtn.dataset.action = 'delete-account'
  dangerActions.append(deleteBtn)

  deleteForm.append(deleteField, dangerActions)
  dangerControlCol.append(dangerFeedback, deleteForm)
  dangerRow.append(dangerLabelCol, dangerControlCol)

  accountSection.append(identityRow, prefsRow, passwordRow, exportRow, dangerRow)

  function setBanner(
    node: HTMLElement,
    tone: 'ok' | 'error' | 'none',
    message = '',
  ): void {
    if (tone === 'none' || !message) {
      node.hidden = true
      node.textContent = ''
      node.className = 'vf-settings-banner'
      node.removeAttribute('role')
      node.removeAttribute('aria-live')
      return
    }
    node.setAttribute('role', tone === 'error' ? 'alert' : 'status')
    node.setAttribute('aria-live', tone === 'error' ? 'assertive' : 'polite')
    node.className =
      tone === 'ok'
        ? 'vf-settings-banner vf-settings-banner-ok'
        : 'vf-settings-banner vf-settings-banner-error'
    node.hidden = false
    node.textContent = message
  }

  function effectiveHasPassword(): boolean | undefined {
    if (typeof hasPassword === 'boolean') return hasPassword
    if (hydratingPasswordStatus) return undefined
    if (currentUser?.auth_provider === 'github') return false
    if (currentUser?.auth_provider === 'password') return true
    return undefined
  }

  function syncDeleteButtonState(): void {
    const emailMatches =
      currentUser !== null && emailsMatchForDeletion(deleteEmailInput.value, currentUser.email)
    deleteBtn.disabled = deletingAccount || !emailMatches
    deleteEmailInput.disabled = deletingAccount || !currentUser
    deleteBtn.textContent = deletingAccount
      ? 'Deleting account…'
      : 'Delete Account Permanently'
  }

  function syncAccountUi(): void {
    accountSection.hidden = !currentUser
    if (!currentUser) return

    const safeGitHub = sanitizeGitHubLogin(currentUser.github_login)
    const pwConfigured = effectiveHasPassword()

    avatarBadge.textContent = userInitials(currentUser)
    identityName.textContent = currentUser.display_name || currentUser.email
    identityEmail.textContent = currentUser.email
    identitySlug.textContent = currentUser.workspace_slug
      ? `Workspace tenant: ${currentUser.workspace_slug}`
      : 'Isolated personal workspace'
    planBadge.textContent = `${planDisplayLabel(currentUser.plan)} plan`

    if (safeGitHub) {
      providerBadge.textContent = `GitHub @${safeGitHub}`
      providerBadge.className = 'badge status-completed vf-settings-provider-badge'
    } else {
      providerBadge.textContent = 'Email & Password'
      providerBadge.className = 'badge severity-info vf-settings-provider-badge'
    }

    if (pwConfigured === true) {
      passwordStatusBadge.textContent = 'Password configured'
      passwordStatusBadge.className = 'badge status-completed vf-settings-password-badge'
    } else if (pwConfigured === false) {
      passwordStatusBadge.textContent = 'GitHub-only (no password set)'
      passwordStatusBadge.className = 'badge status-running vf-settings-password-badge'
    } else {
      passwordStatusBadge.textContent = 'Checking password status…'
      passwordStatusBadge.className = 'badge status-queued vf-settings-password-badge'
    }

    const pwStatusPending = pwConfigured === undefined
    const requiresCurrentPw = pwConfigured === true
    currentPwField.hidden = !requiresCurrentPw
    currentPwInput.required = requiresCurrentPw
    currentPwInput.disabled = passwordSubmitting || pwStatusPending
    newPwInput.disabled = passwordSubmitting || pwStatusPending
    confirmPwInput.disabled = passwordSubmitting || pwStatusPending
    passwordSubmitBtn.disabled = passwordSubmitting || pwStatusPending

    if (pwConfigured === true) {
      passwordModeBadge.textContent = 'Password Configured'
      passwordModeBadge.className = 'badge status-completed'
      passwordSubtitle.textContent =
        'Change your password at any time. Updating your password signs out all other active sessions.'
      passwordSubmitBtn.textContent = passwordSubmitting ? 'Updating password…' : 'Update Password'
    } else if (pwConfigured === false) {
      passwordModeBadge.textContent = 'No Password Set'
      passwordModeBadge.className = 'badge status-running'
      passwordSubtitle.textContent =
        'Your account currently uses GitHub OAuth only. Set a password to also sign in with your email address.'
      passwordSubmitBtn.textContent = passwordSubmitting ? 'Setting password…' : 'Set Password'
    } else {
      passwordModeBadge.textContent = 'Checking…'
      passwordModeBadge.className = 'badge status-queued'
      passwordSubtitle.textContent =
        'Checking whether a password is already configured for this account…'
      passwordSubmitBtn.textContent = 'Checking account status…'
    }

    exportBtn.disabled = exportingData
    exportBtn.textContent = exportingData
      ? 'Preparing JSON export…'
      : 'Download Workspace Export (.json)'

    syncPreferencesUi()

    deleteHint.textContent = `Type ${currentUser.email}`
    deleteEmailInput.placeholder = currentUser.email
    syncDeleteButtonState()
  }

  function syncPreferencesUi(): void {
    if (!currentUser) return
    const effectiveName =
      prefsDraft.displayName !== undefined ? prefsDraft.displayName : currentUser.display_name || ''
    const effectiveSeverity =
      prefsDraft.severityThreshold !== undefined
        ? prefsDraft.severityThreshold
        : serverPrefs.severity_threshold
    const effectiveAutoReview =
      prefsDraft.autoReviewPrs !== undefined
        ? prefsDraft.autoReviewPrs
        : serverPrefs.auto_review_prs
    const effectiveEmailDigest =
      prefsDraft.emailDigest !== undefined ? prefsDraft.emailDigest : serverPrefs.email_digest

    if (prefsNameInput.value !== effectiveName) {
      prefsNameInput.value = effectiveName
    }
    if (prefsSevSelect.value !== effectiveSeverity) {
      prefsSevSelect.value = effectiveSeverity
    }
    for (const child of Array.from(prefsSevSelect.children)) {
      const opt = child as HTMLOptionElement
      opt.selected = opt.value === effectiveSeverity
    }
    prefsAutoCheck.checked = effectiveAutoReview
    prefsAutoState.textContent = effectiveAutoReview ? 'Enabled' : 'Disabled'
    prefsDigestCheck.checked = effectiveEmailDigest
    prefsDigestState.textContent = effectiveEmailDigest ? 'Enabled' : 'Disabled'
    prefsPlanValue.textContent = planDisplayLabel(normalizePlan(currentUser.plan))

    prefsNameInput.disabled = prefsSubmitting
    prefsSevSelect.disabled = prefsSubmitting
    prefsAutoCheck.disabled = prefsSubmitting
    prefsDigestCheck.disabled = prefsSubmitting
    prefsSubmitBtn.setAttribute('aria-disabled', prefsSubmitting ? 'true' : 'false')
    prefsSubmitBtn.setAttribute('aria-busy', prefsSubmitting ? 'true' : 'false')
    prefsSubmitBtn.textContent = prefsSubmitting ? 'Saving preferences…' : 'Save Preferences'
  }

  function resetPreferencesStateForAccountChange(): void {
    prefsAccountEpoch += 1
    prefsLoadEpoch += 1
    prefsRequestController?.abort()
    prefsRequestController = null
    prefsSubmitting = false
    prefsHydrated = false
    prefsHydratedUserId = null
    prefsHydratingUserId = null
    prefsDraft = {}
    prefsDraftRevision = 0
    serverPrefs = DEFAULT_PREFERENCES
    setBanner(prefsFeedback, 'none')
  }

  function nextPrefsAbortSignal(): AbortSignal {
    prefsRequestController?.abort()
    prefsRequestController = new AbortController()
    return prefsRequestController.signal
  }

  function abortGuardedFetch(baseFetch: typeof fetch, reqSignal: AbortSignal): typeof fetch {
    const makeAbortError = (): Error => {
      const err = new Error('The operation was aborted.')
      err.name = 'AbortError'
      return err
    }
    return async (input, init) => {
      if (reqSignal.aborted) throw makeAbortError()
      const response = await baseFetch(input, init)
      if (reqSignal.aborted) throw makeAbortError()
      return response
    }
  }

  async function hydratePreferences(): Promise<void> {
    if (signal.aborted || !currentUser || !fetchFn) return
    const targetUserId = currentUser.id
    if (prefsHydratedUserId === targetUserId || prefsHydratingUserId === targetUserId) return
    prefsHydratingUserId = targetUserId
    const epoch = ++prefsLoadEpoch
    const accountEpoch = prefsAccountEpoch
    const reqSignal = nextPrefsAbortSignal()
    const guardedFetch = abortGuardedFetch(fetchFn, reqSignal)

    try {
      const payload = await fetchMyDashboard({ fetchImpl: guardedFetch, signal: reqSignal })
      if (
        signal.aborted ||
        reqSignal.aborted ||
        epoch !== prefsLoadEpoch ||
        accountEpoch !== prefsAccountEpoch ||
        !currentUser ||
        currentUser.id !== targetUserId
      ) {
        return
      }
      prefsHydrated = true
      prefsHydratedUserId = targetUserId
      currentUser = payload.user
      serverPrefs = normalizeUserPreferences(payload.preferences)
      syncAccountUi()
    } catch {
      // Keep default/cached preferences silently and allow retry on a future hydration attempt.
    } finally {
      if (
        prefsHydratingUserId === targetUserId &&
        epoch === prefsLoadEpoch &&
        accountEpoch === prefsAccountEpoch
      ) {
        prefsHydratingUserId = null
      }
    }
  }

  prefsNameInput.addEventListener(
    'input',
    () => {
      prefsDraft.displayName = prefsNameInput.value
      prefsDraftRevision += 1
    },
    { signal },
  )
  prefsSevSelect.addEventListener(
    'change',
    () => {
      prefsDraft.severityThreshold = normalizeSeverityThreshold(prefsSevSelect.value)
      prefsDraftRevision += 1
    },
    { signal },
  )
  prefsAutoCheck.addEventListener(
    'change',
    () => {
      prefsDraft.autoReviewPrs = prefsAutoCheck.checked
      prefsDraftRevision += 1
      prefsAutoState.textContent = prefsAutoCheck.checked ? 'Enabled' : 'Disabled'
    },
    { signal },
  )
  prefsDigestCheck.addEventListener(
    'change',
    () => {
      prefsDraft.emailDigest = prefsDigestCheck.checked
      prefsDraftRevision += 1
      prefsDigestState.textContent = prefsDigestCheck.checked ? 'Enabled' : 'Disabled'
    },
    { signal },
  )

  prefsForm.addEventListener(
    'submit',
    (event) => {
      event.preventDefault()
      if (prefsSubmitting || !currentUser) return
      setBanner(prefsFeedback, 'none')

      const submitUserId = currentUser.id
      const submitAccountEpoch = prefsAccountEpoch
      const nextName = prefsNameInput.value.trim()
      const currentStoredName = (currentUser.display_name || '').trim()
      const nameTouched =
        prefsDraft.displayName !== undefined || nextName !== currentStoredName
      const nextSeverity = normalizeSeverityThreshold(prefsSevSelect.value)
      const nextAutoReview = prefsAutoCheck.checked
      const nextEmailDigest = prefsDigestCheck.checked

      if (nameTouched && !nextName) {
        prefsDraft.displayName = prefsNameInput.value
        prefsDraftRevision += 1
        setBanner(
          prefsFeedback,
          'error',
          `Display name must be between 1 and ${MAX_DISPLAY_NAME_RUNES} characters.`,
        )
        return
      }
      if (nameTouched && Array.from(nextName).length > MAX_DISPLAY_NAME_RUNES) {
        prefsDraft.displayName = prefsNameInput.value
        prefsDraftRevision += 1
        setBanner(
          prefsFeedback,
          'error',
          `Display name must be ${MAX_DISPLAY_NAME_RUNES} characters or fewer.`,
        )
        return
      }

      let payload: {
        display_name?: string
        preferences?: Partial<UserPreferences>
      }
      if (prefsHydrated) {
        prefsDraft = {
          displayName: prefsNameInput.value,
          severityThreshold: nextSeverity,
          autoReviewPrs: nextAutoReview,
          emailDigest: nextEmailDigest,
        }
        prefsDraftRevision += 1
        payload = {
          ...(nameTouched && nextName ? { display_name: nextName } : {}),
          preferences: {
            severity_threshold: nextSeverity,
            auto_review_prs: nextAutoReview,
            email_digest: nextEmailDigest,
          },
        }
      } else {
        // Before initial hydration succeeds, only send explicitly edited fields so untouched
        // server-side preferences are never overwritten with fallback defaults.
        const touchedPrefs: {
          severity_threshold?: SeverityThreshold
          auto_review_prs?: boolean
          email_digest?: boolean
        } = {}
        if (prefsDraft.severityThreshold !== undefined) {
          touchedPrefs.severity_threshold = nextSeverity
        }
        if (prefsDraft.autoReviewPrs !== undefined) {
          touchedPrefs.auto_review_prs = nextAutoReview
        }
        if (prefsDraft.emailDigest !== undefined) {
          touchedPrefs.email_digest = nextEmailDigest
        }
        const hasTouchedPrefs = Object.keys(touchedPrefs).length > 0
        if (!hasTouchedPrefs && !nameTouched) {
          setBanner(
            prefsFeedback,
            'error',
            'Still loading your current workspace preferences. Edit a field or try again in a moment.',
          )
          void hydratePreferences()
          return
        }
        if (nameTouched) {
          prefsDraft.displayName = prefsNameInput.value
        }
        prefsDraftRevision += 1
        payload = {
          ...(nameTouched && nextName ? { display_name: nextName } : {}),
          ...(hasTouchedPrefs ? { preferences: touchedPrefs } : {}),
        }
      }

      const submitRevision = prefsDraftRevision
      prefsSubmitting = true
      prefsHydratingUserId = null
      prefsLoadEpoch += 1
      const reqSignal = nextPrefsAbortSignal()
      const guardedFetch = fetchFn ? abortGuardedFetch(fetchFn, reqSignal) : undefined
      syncPreferencesUi()

      void updateUserPreferences(payload, { fetchImpl: guardedFetch, signal: reqSignal })
        .then((updated) => {
          if (
            signal.aborted ||
            reqSignal.aborted ||
            submitAccountEpoch !== prefsAccountEpoch ||
            !currentUser ||
            currentUser.id !== submitUserId
          ) {
            return
          }
          prefsSubmitting = false
          if (updated?.user?.id) {
            currentUser = updated.user
          }
          serverPrefs = normalizeUserPreferences(updated?.preferences)
          prefsHydrated = true
          prefsHydratedUserId = updated?.user?.id || submitUserId
          if (prefsDraftRevision === submitRevision) {
            prefsDraft = {}
          }
          syncAccountUi()
          setBanner(prefsFeedback, 'ok', 'Preferences saved to your isolated workspace.')
          showToast('Workspace preferences saved.', 'ok')
          options.onUserUpdated?.()
        })
        .catch((error: unknown) => {
          if (
            signal.aborted ||
            reqSignal.aborted ||
            submitAccountEpoch !== prefsAccountEpoch ||
            !currentUser ||
            currentUser.id !== submitUserId
          ) {
            return
          }
          prefsSubmitting = false
          syncPreferencesUi()
          setBanner(
            prefsFeedback,
            'error',
            formatSettingsError(error, 'Could not save preferences. Please try again.'),
          )
        })
    },
    { signal },
  )

  passwordForm.addEventListener(
    'submit',
    (event) => {
      event.preventDefault()
      if (passwordSubmitting || !currentUser) return
      setBanner(passwordFeedback, 'none')

      const pwState = effectiveHasPassword()
      if (pwState === undefined) {
        setBanner(passwordFeedback, 'error', 'Still checking your account password status. Please wait a moment.')
        return
      }
      const requiresCurrent = pwState
      if (requiresCurrent && !currentPwInput.value) {
        setBanner(passwordFeedback, 'error', 'Enter your current password.')
        return
      }

      const pwValidation = validateNewPasswordPair(newPwInput.value, confirmPwInput.value)
      if (!pwValidation.ok) {
        setBanner(passwordFeedback, 'error', pwValidation.error)
        return
      }

      const wasSettingFirstPassword = !requiresCurrent
      passwordSubmitting = true
      syncAccountUi()

      void changeAccountPassword(
        {
          ...(requiresCurrent ? { current_password: currentPwInput.value } : {}),
          new_password: pwValidation.password,
        },
        { fetchImpl: fetchFn, signal },
      )
        .then((result) => {
          if (signal.aborted) return
          passwordSubmitting = false
          hasPassword = true
          currentPwInput.value = ''
          newPwInput.value = ''
          confirmPwInput.value = ''
          syncAccountUi()

          const sessionSuffix =
            result.revoked_sessions > 0
              ? ` Signed out ${result.revoked_sessions} other active ${
                  result.revoked_sessions === 1 ? 'session' : 'sessions'
                }.`
              : ''
          const msg = wasSettingFirstPassword
            ? `Password set successfully.${sessionSuffix}`
            : `Password updated successfully.${sessionSuffix}`
          setBanner(passwordFeedback, 'ok', msg)
          showToast(wasSettingFirstPassword ? 'Account password set.' : 'Password updated.', 'ok')
        })
        .catch((error: unknown) => {
          if (signal.aborted) return
          passwordSubmitting = false
          syncAccountUi()
          setBanner(
            passwordFeedback,
            'error',
            formatSettingsError(error, 'Could not update your password. Please try again.'),
          )
        })
    },
    { signal },
  )

  exportBtn.addEventListener(
    'click',
    () => {
      if (exportingData || !currentUser) return
      setBanner(exportFeedback, 'none')
      exportingData = true
      syncAccountUi()

      void exportAccountData({ fetchImpl: fetchFn, signal })
        .then((result) => {
          if (signal.aborted) return
          const started = downloadFn(result.filename, result.text, result.contentType) !== false
          exportingData = false
          syncAccountUi()
          if (!started) {
            setBanner(
              exportFeedback,
              'error',
              'Export snapshot fetched, but automatic browser downloads are unavailable in this environment.',
            )
            return
          }
          setBanner(
            exportFeedback,
            'ok',
            `Downloaded ${result.filename} (${formatByteSize(result.bytes)}).`,
          )
          showToast(`Exported ${result.filename}`, 'ok')
        })
        .catch((error: unknown) => {
          if (signal.aborted) return
          exportingData = false
          syncAccountUi()
          setBanner(
            exportFeedback,
            'error',
            formatSettingsError(error, 'Could not export your account data right now.'),
          )
        })
    },
    { signal },
  )

  deleteEmailInput.addEventListener('input', syncDeleteButtonState, { signal })
  deleteEmailInput.addEventListener('change', syncDeleteButtonState, { signal })

  deleteForm.addEventListener(
    'submit',
    (event) => {
      event.preventDefault()
      if (deletingAccount || !currentUser) return
      setBanner(dangerFeedback, 'none')

      if (!emailsMatchForDeletion(deleteEmailInput.value, currentUser.email)) {
        setBanner(
          dangerFeedback,
          'error',
          `Type your exact account email (${currentUser.email}) to confirm permanent deletion.`,
        )
        syncDeleteButtonState()
        return
      }

      deletingAccount = true
      syncDeleteButtonState()

      void deleteAccount(deleteEmailInput.value, { fetchImpl: fetchFn, signal })
        .then(() => {
          if (signal.aborted) return
          deletingAccount = false
          currentUser = null
          hasPassword = undefined
          deleteEmailInput.value = ''
          syncAccountUi()
          if (options.onAccountDeleted) {
            options.onAccountDeleted()
          } else if (options.onNavigate) {
            options.onNavigate('/')
          } else if (
            typeof window !== 'undefined' &&
            window.location &&
            typeof window.location.assign === 'function'
          ) {
            window.location.assign('/')
          }
        })
        .catch((error: unknown) => {
          if (signal.aborted) return
          deletingAccount = false
          syncDeleteButtonState()
          setBanner(
            dangerFeedback,
            'error',
            formatSettingsError(error, 'Could not delete your account. Please try again.'),
          )
        })
    },
    { signal },
  )

  // --- Unified Integrations, CLI/MCP, Service Health & Capabilities Rows ---
  const workspaceRows = el('div', undefined, 'vf-settings-rows')

  // Row 5: GitHub App & CLI/MCP
  const integrationsRow = el('section', undefined, 'vf-settings-row vf-settings-card')
  integrationsRow.dataset.settingsSection = 'integrations'
  const integrationsLabelCol = el('div', undefined, 'vf-settings-row-label')
  const ghTop = el('div', undefined, 'vf-settings-card-head')
  ghTop.append(el('h2', 'GitHub App & CLI / MCP'), el('span', 'Live', 'badge status-completed'))
  integrationsLabelCol.append(
    ghTop,
    el(
      'p',
      'Install veriforge-code-review for automatic PR reviews, or run @sieralabsveriforge/* CLI, MCP, and SDK tools directly from your terminal.',
      'muted',
    ),
    el(
      'p',
      'Webhook: POST /v1/webhooks/github-app · 20 reviews/hr per installation · skips drafts & bots.',
      'vf-settings-meta',
    ),
  )

  const integrationsControlCol = el('div', undefined, 'vf-settings-row-control')
  const ghActions = el('div', undefined, 'vf-settings-actions')
  const installLink = el('a', 'Install GitHub App', 'primary-button vf-settings-link-btn')
  installLink.href = GITHUB_APP_INSTALL_URL
  installLink.target = '_blank'
  installLink.rel = 'noopener noreferrer'
  const repoLink = el('a', 'Self-host docs on GitHub', 'secondary-button vf-settings-link-btn')
  repoLink.href = GITHUB_REPO_URL
  repoLink.target = '_blank'
  repoLink.rel = 'noopener noreferrer'
  ghActions.append(installLink, repoLink)

  const cmdList = el('div', undefined, 'vf-settings-cmd-grid')
  cmdList.append(
    copyableCommandRow('CLI (npx)', INSTALL_COMMANDS.cliNpx, signal),
    copyableCommandRow('CLI (global)', INSTALL_COMMANDS.cliGlobal, signal),
    copyableCommandRow('MCP Server (stdio)', INSTALL_COMMANDS.mcpNpx, signal),
    copyableCommandRow('TypeScript SDK', INSTALL_COMMANDS.sdk, signal),
  )
  integrationsControlCol.append(ghActions, cmdList)
  integrationsRow.append(integrationsLabelCol, integrationsControlCol)

  // Row 6: Service Health & Quotas
  const healthRow = el('section', undefined, 'vf-settings-row vf-settings-card')
  healthRow.dataset.settingsSection = 'health'
  const healthLabelCol = el('div', undefined, 'vf-settings-row-label')
  const healthTop = el('div', undefined, 'vf-settings-card-head')
  const healthBadge = el('span', undefined, 'badge status-queued')
  const setHealthBadge = (label: string, className: string, pulse = false): void => {
    healthBadge.className = `badge ${className}`
    healthBadge.replaceChildren(
      el('span', undefined, pulse ? 'vf-dot vf-dot-live' : 'vf-dot'),
      document.createTextNode(label),
    )
  }
  setHealthBadge('Checking…', 'status-queued', true)
  healthTop.append(el('h2', 'Service Health & Quotas'), healthBadge)

  const healthMessage = el('p', 'Probing GET /healthz on the current origin…', 'muted')
  healthLabelCol.append(healthTop, healthMessage)

  const healthControlCol = el('div', undefined, 'vf-settings-row-control')
  const quotaList = el('ul', undefined, 'vf-settings-list')
  for (const line of [
    `Open access pricing: ${PRICING_FACTS.priceLabel} (${PRICING_FACTS.accessModel})`,
    `Open review rate limit: ${PRICING_FACTS.reviewsPerHourPerIp} requests/hour per IP`,
    `Max review input: ${PRICING_FACTS.maxFiles} files · ${PRICING_FACTS.maxCharacters.toLocaleString('en-US')} chars · up to ${PRICING_FACTS.maxChunks} chunks`,
  ]) {
    quotaList.append(el('li', line))
  }
  const healthActions = el('div', undefined, 'vf-settings-actions')
  const checkNowBtn = el('button', 'Re-check health', 'secondary-button') as HTMLButtonElement
  checkNowBtn.type = 'button'
  healthActions.append(checkNowBtn)
  healthControlCol.append(quotaList, healthActions)
  healthRow.append(healthLabelCol, healthControlCol)

  // Row 7: Honest Capabilities Matrix (flat hairline table)
  const capSection = el('section', undefined, 'vf-settings-capabilities')
  capSection.dataset.settingsSection = 'capabilities'
  const capHead = el('div', undefined, 'vf-settings-capabilities-head')
  capHead.append(
    el('h2', 'Live Capabilities & Scope'),
    el(
      'p',
      'Every screen in Veriforge maps directly to a real backend endpoint or browser engine.',
      'muted',
    ),
  )
  const tableWrap = el('div', undefined, 'table-scroll')
  const table = el('table')
  const thead = el('thead')
  const headRow = el('tr')
  for (const label of ['Capability', 'Status', 'Backing implementation']) {
    headRow.append(el('th', label))
  }
  thead.append(headRow)
  const tbody = el('tbody')
  for (const row of CAPABILITY_MATRIX) {
    const tr = el('tr')
    tr.append(el('td', row.feature))
    const statusTd = el('td')
    const badgeClass =
      row.status === 'live'
        ? 'badge status-completed'
        : row.status === 'auth-required'
          ? 'badge status-running'
          : 'badge severity-info'
    statusTd.append(el('span', row.statusLabel, badgeClass))
    tr.append(statusTd, el('td', row.backing))
    tbody.append(tr)
  }
  table.append(thead, tbody)
  tableWrap.append(table)
  capSection.append(capHead, tableWrap)

  workspaceRows.append(integrationsRow, healthRow, capSection)
  wrapper.append(header, accountSection, workspaceRows)
  syncAccountUi()
  root.replaceChildren(wrapper)

  const unsubscribeAuth = subscribeAuthState((nextUser) => {
    if (signal.aborted) return
    const prevUserId = currentUser?.id ?? null
    const nextUserId = nextUser?.id ?? null
    currentUser = nextUser
    if (!nextUser) {
      hasPassword = undefined
      resetPreferencesStateForAccountChange()
    } else {
      const cachedPw = getCachedHasPassword()
      if (typeof cachedPw === 'boolean') {
        hasPassword = cachedPw
      } else if (prevUserId !== nextUserId) {
        hasPassword = undefined
      }
      if (prevUserId !== nextUserId) {
        resetPreferencesStateForAccountChange()
        void hydratePreferences()
      } else if (!prefsHydrated && !prefsSubmitting && prefsHydratingUserId !== nextUserId) {
        void hydratePreferences()
      }
    }
    syncAccountUi()
  })

  if (currentUser && options.initialPreferences === undefined && fetchFn) {
    void hydratePreferences()
  }

  if (hydratingPasswordStatus && fetchFn) {
    void fetchAuthMe({ fetchImpl: fetchFn, signal })
      .then((session) => {
        if (signal.aborted) return
        hydratingPasswordStatus = false
        if (session.authenticated && session.user) {
          currentUser = session.user
          if (typeof session.has_password === 'boolean') {
            hasPassword = session.has_password
          }
        }
        syncAccountUi()
      })
      .catch(() => {
        if (signal.aborted) return
        hydratingPasswordStatus = false
        syncAccountUi()
      })
  }

  async function runHealthProbe(): Promise<void> {
    if (!fetchFn) {
      setHealthBadge('Unreachable', 'status-failed', false)
      healthMessage.textContent = 'Health probe is unavailable in this environment.'
      return
    }
    checkNowBtn.disabled = true
    setHealthBadge('Checking…', 'status-queued', true)
    try {
      const result = await probeServiceHealth(fetchFn, signal)
      if (signal.aborted) return
      if (result.kind === 'ok') {
        setHealthBadge('Healthy', 'status-completed', false)
        healthMessage.textContent = `GET /healthz returned 200 OK (${result.service}) at ${formatCheckedTime(result.checkedAt)}.`
      } else if (result.kind === 'error') {
        setHealthBadge('Unreachable', 'status-failed', false)
        healthMessage.textContent = `${result.message} Checked at ${formatCheckedTime(result.checkedAt)}.`
      }
    } catch (error: unknown) {
      if (signal.aborted) return
      setHealthBadge('Unreachable', 'status-failed', false)
      healthMessage.textContent = formatSettingsError(
        error,
        'Could not probe GET /healthz on the current origin.',
      )
    } finally {
      if (!signal.aborted) {
        checkNowBtn.disabled = false
      }
    }
  }

  checkNowBtn.addEventListener(
    'click',
    () => {
      void runHealthProbe()
    },
    { signal },
  )

  void runHealthProbe()

  return () => {
    unsubscribeAuth()
    controller.abort()
  }
}

function installSettingsStyle(): void {
  // Settings styles are loaded dynamically via src/styles/settings.css in src/main.ts.
}
