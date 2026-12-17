import {
  AuthApiError,
  buildAuthHref,
  buildGitHubAuthStartUrl,
  describeOAuthError,
  fetchAuthProviders,
  loginAccount,
  normalizePlan,
  sanitizeNextPath,
  signupAccount,
  type AuthPlan,
  type AuthUser,
} from './auth-client'
import { createPublicFooter, createPublicHeader } from './public-chrome'

export type AuthMode = 'login' | 'signup'

export type AuthPlanOption = Readonly<{
  id: AuthPlan
  label: string
  price: string
}>

export const AUTH_PLAN_OPTIONS: readonly AuthPlanOption[] = [
  { id: 'free', label: 'Free', price: '$0' },
  { id: 'pro', label: 'Pro', price: '$15/seat/mo' },
  { id: 'team', label: 'Team', price: '$49/team/mo' },
] as const

const EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

export type AuthFormValidationResult =
  | Readonly<{ ok: true; email: string; password: string; displayName?: string }>
  | Readonly<{ ok: false; error: string }>

export function validateAuthForm(
  mode: AuthMode,
  raw: Readonly<{ email: string; password: string; displayName?: string }>,
): AuthFormValidationResult {
  const email = raw.email.trim().toLowerCase()
  const password = raw.password
  const displayName = raw.displayName?.trim()

  if (!email || !EMAIL_PATTERN.test(email)) {
    return { ok: false, error: 'Enter a valid email address.' }
  }
  if (!password) {
    return { ok: false, error: 'Enter your password.' }
  }
  if (mode === 'signup' && password.length < 8) {
    return { ok: false, error: 'Password must be at least 8 characters long.' }
  }
  if (mode === 'signup' && displayName && displayName.length > 80) {
    return { ok: false, error: 'Display name must be 80 characters or fewer.' }
  }
  return {
    ok: true,
    email,
    password,
    ...(displayName ? { displayName } : {}),
  }
}

export function authErrorMessage(mode: AuthMode, error: unknown): string {
  if (error instanceof AuthApiError) {
    if (error.status === 409) {
      return error.message || 'An account with this email already exists. Try signing in instead.'
    }
    if (error.status === 401) {
      return error.message || 'Incorrect email or password. Please try again.'
    }
    return error.message
  }
  if (error instanceof Error && error.message.trim()) {
    return error.message.trim()
  }
  return mode === 'signup'
    ? 'Could not create your account right now. Please try again.'
    : 'Could not sign you in right now. Please try again.'
}

const SVG_NS = 'http://www.w3.org/2000/svg'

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

function createGitHubOctocatIcon(): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, 'svg')
  svg.setAttribute('viewBox', '0 0 24 24')
  svg.setAttribute('width', '18')
  svg.setAttribute('height', '18')
  svg.setAttribute('fill', 'currentColor')
  svg.setAttribute('aria-hidden', 'true')
  svg.setAttribute('class', 'vf-auth-github-icon')
  const path = document.createElementNS(SVG_NS, 'path')
  path.setAttribute(
    'd',
    'M12 .5C5.65.5.5 5.65.5 12c0 5.08 3.29 9.39 7.86 10.91.58.11.79-.25.79-.56 0-.28-.01-1.02-.02-2-3.2.7-3.88-1.54-3.88-1.54-.52-1.33-1.28-1.68-1.28-1.68-1.05-.72.08-.7.08-.7 1.16.08 1.77 1.19 1.77 1.19 1.03 1.77 2.71 1.26 3.37.96.1-.75.4-1.26.73-1.55-2.56-.29-5.25-1.28-5.25-5.69 0-1.26.45-2.28 1.19-3.09-.12-.29-.52-1.46.11-3.05 0 0 .97-.31 3.17 1.18a11.03 11.03 0 0 1 5.77 0c2.2-1.49 3.17-1.18 3.17-1.18.63 1.59.23 2.76.11 3.05.74.81 1.19 1.83 1.19 3.09 0 4.42-2.69 5.4-5.26 5.68.41.36.78 1.06.78 2.14 0 1.55-.01 2.8-.01 3.18 0 .31.21.68.8.56A11.51 11.51 0 0 0 23.5 12C23.5 5.65 18.35.5 12 .5Z',
  )
  svg.append(path)
  return svg
}

function createGitHubAuthBlock(options: Readonly<{
  href: string
  noteId: string
  extraButtonClass?: string
  fetchImpl?: typeof fetch
  signal: AbortSignal
}>): Readonly<{
  container: HTMLDivElement
  button: HTMLAnchorElement
  note: HTMLParagraphElement
}> {
  const container = el('div', undefined, 'vf-auth-oauth')
  const buttonClass = options.extraButtonClass
    ? `vf-auth-github-btn ${options.extraButtonClass}`
    : 'vf-auth-github-btn'
  const button = el('a', undefined, buttonClass) as HTMLAnchorElement
  button.href = options.href
  button.dataset.authProvider = 'github'
  button.append(createGitHubOctocatIcon(), el('span', 'Continue with GitHub'))

  const note = el(
    'p',
    'GitHub sign-in is not configured on this deployment yet. Use email & password below.',
    'vf-auth-github-note',
  ) as HTMLParagraphElement
  note.id = options.noteId
  note.hidden = true

  let githubAvailable = true
  button.addEventListener(
    'click',
    (event) => {
      if (!githubAvailable) {
        event.preventDefault()
      }
    },
    { signal: options.signal },
  )

  void fetchAuthProviders(options.fetchImpl, options.signal)
    .then((providers) => {
      if (options.signal.aborted) return
      if (!providers.github) {
        githubAvailable = false
        button.setAttribute('aria-disabled', 'true')
        button.setAttribute('aria-describedby', options.noteId)
        button.classList.add('is-disabled')
        note.hidden = false
      }
    })
    .catch(() => {
      // Never leak unhandled rejections if a custom fetch implementation throws unexpectedly.
    })

  container.append(button, note)
  return { container, button, note }
}

function createAuthDivider(): HTMLDivElement {
  const divider = el('div', undefined, 'vf-auth-divider')
  divider.setAttribute('role', 'separator')
  divider.append(el('span', 'or continue with email'))
  return divider
}

function bindInternalLink(
  link: HTMLAnchorElement,
  href: string,
  onNavigate: ((path: string) => void) | undefined,
  signal: AbortSignal,
): void {
  link.href = href
  if (!onNavigate) return
  link.addEventListener(
    'click',
    (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
      event.preventDefault()
      onNavigate(href)
    },
    { signal },
  )
}

export type MountAuthPageOptions = Readonly<{
  mode: AuthMode
  search?: string
  onNavigate?: (path: string) => void
  onAuthenticated?: (user: AuthUser, nextPath: string) => void
  fetchImpl?: typeof fetch
  probeHealth?: boolean
}>

export function mountAuthPage(
  root: HTMLElement,
  options: MountAuthPageOptions,
): () => void {
  const controller = new AbortController()
  const { signal } = controller

  const rawSearch =
    options.search !== undefined
      ? options.search
      : typeof window !== 'undefined'
        ? window.location.search
        : ''
  const params = new URLSearchParams(rawSearch)
  const safeNext = sanitizeNextPath(params.get('next'), '/dashboard')
  let activeMode: AuthMode = options.mode
  let selectedPlan: AuthPlan = normalizePlan(params.get('plan'))
  let submitting = false

  function updateDocumentTitle(): void {
    document.title =
      activeMode === 'signup'
        ? 'Create Personal Dashboard — Veriforge'
        : 'Sign In — Veriforge'
  }
  updateDocumentTitle()

  const wrapper = el('div', undefined, 'vf-landing-root vf-auth-root')
  const header = createPublicHeader({
    activePath: activeMode === 'signup' ? '/signup' : '/login',
    signal,
    onNavigate: options.onNavigate,
  })

  const main = el('main', undefined, 'vf-auth-main')
  const shell = el('div', undefined, 'vf-auth-shell')
  const card = el('section', undefined, 'vf-auth-card')
  card.setAttribute('aria-label', 'Account authentication')

  const head = el('div', undefined, 'vf-auth-card-head')
  const kickerRow = el('div', undefined, 'vf-auth-kicker-row')
  const isolationPill = el('span', undefined, 'vf-auth-isolation-pill')
  const isolationDot = el('span', undefined, 'vf-auth-isolation-dot')
  isolationDot.setAttribute('aria-hidden', 'true')
  isolationPill.append(isolationDot, document.createTextNode('1 User = 1 Isolated Dashboard'))
  kickerRow.append(isolationPill)

  const titleEl = el('h1')
  const subtitleEl = el('p', undefined, 'vf-auth-subtitle')
  head.append(kickerRow, titleEl, subtitleEl)

  const nextHint = el('p', `After sign-in, you will return to ${safeNext}`, 'vf-auth-next-hint')
  nextHint.hidden = safeNext === '/dashboard'
  head.append(nextHint)

  // Mode switcher tabs
  const tabs = el('div', undefined, 'vf-auth-tabs')
  tabs.setAttribute('role', 'tablist')
  tabs.setAttribute('aria-label', 'Authentication mode')

  const loginTab = el('button', 'Sign In', 'vf-auth-tab') as HTMLButtonElement
  loginTab.type = 'button'
  loginTab.setAttribute('role', 'tab')
  loginTab.dataset.authMode = 'login'

  const signupTab = el('button', 'Create Account', 'vf-auth-tab') as HTMLButtonElement
  signupTab.type = 'button'
  signupTab.setAttribute('role', 'tab')
  signupTab.dataset.authMode = 'signup'

  tabs.append(loginTab, signupTab)

  // Form
  const form = el('form', undefined, 'vf-auth-form') as HTMLFormElement
  form.noValidate = true

  // Display name (signup only)
  const nameField = el('div', undefined, 'vf-auth-field')
  const nameLabel = el('label', 'Display name', 'vf-auth-label') as HTMLLabelElement
  nameLabel.htmlFor = 'vf-auth-display-name'
  nameLabel.append(el('span', 'Optional', 'vf-auth-label-hint'))
  const nameInput = el('input', undefined, 'vf-auth-input') as HTMLInputElement
  nameInput.id = 'vf-auth-display-name'
  nameInput.name = 'display_name'
  nameInput.type = 'text'
  nameInput.placeholder = 'Ada Lovelace'
  nameInput.autocomplete = 'name'
  nameField.append(nameLabel, nameInput)

  // Email
  const emailField = el('div', undefined, 'vf-auth-field')
  const emailLabel = el('label', 'Email address', 'vf-auth-label') as HTMLLabelElement
  emailLabel.htmlFor = 'vf-auth-email'
  const emailInput = el('input', undefined, 'vf-auth-input') as HTMLInputElement
  emailInput.id = 'vf-auth-email'
  emailInput.name = 'email'
  emailInput.type = 'email'
  emailInput.required = true
  emailInput.placeholder = 'you@company.com'
  emailInput.autocomplete = 'email'
  emailField.append(emailLabel, emailInput)

  // Password
  const passwordField = el('div', undefined, 'vf-auth-field')
  const passwordLabel = el('label', 'Password', 'vf-auth-label') as HTMLLabelElement
  passwordLabel.htmlFor = 'vf-auth-password'
  const passwordHint = el('span', 'Min 8 characters', 'vf-auth-label-hint')
  passwordLabel.append(passwordHint)
  const passwordInput = el('input', undefined, 'vf-auth-input') as HTMLInputElement
  passwordInput.id = 'vf-auth-password'
  passwordInput.name = 'password'
  passwordInput.type = 'password'
  passwordInput.required = true
  passwordInput.placeholder = '••••••••'
  passwordField.append(passwordLabel, passwordInput)

  // Plan tier pills (signup only)
  const planField = el('div', undefined, 'vf-auth-field')
  const planLabel = el('span', 'Workspace plan', 'vf-auth-label')
  planLabel.id = 'vf-auth-plan-label'
  const planGroup = el('div', undefined, 'vf-plan-selector')
  planGroup.setAttribute('role', 'radiogroup')
  planGroup.setAttribute('aria-labelledby', 'vf-auth-plan-label')

  const planButtons = new Map<AuthPlan, HTMLButtonElement>()
  for (const option of AUTH_PLAN_OPTIONS) {
    const btn = el('button', undefined, 'vf-plan-option') as HTMLButtonElement
    btn.type = 'button'
    btn.setAttribute('role', 'radio')
    btn.dataset.planOption = option.id
    btn.append(
      el('span', option.label, 'vf-plan-option-name'),
      el('span', option.price, 'vf-plan-option-price'),
    )
    btn.addEventListener(
      'click',
      () => {
        selectedPlan = option.id
        syncPlanUi()
      },
      { signal },
    )
    planButtons.set(option.id, btn)
    planGroup.append(btn)
  }
  planField.append(planLabel, planGroup)

  const errorBanner = el('div', undefined, 'vf-auth-error')
  errorBanner.setAttribute('role', 'alert')
  errorBanner.setAttribute('aria-live', 'assertive')
  errorBanner.hidden = true

  const githubBlock = createGitHubAuthBlock({
    href: buildGitHubAuthStartUrl({
      plan: activeMode === 'signup' ? selectedPlan : 'free',
      next: safeNext,
    }),
    noteId: 'vf-auth-github-note',
    fetchImpl: options.fetchImpl,
    signal,
  })
  const authDivider = createAuthDivider()

  const submitBtn = el('button', undefined, 'vf-auth-submit') as HTMLButtonElement
  submitBtn.type = 'submit'

  form.append(nameField, emailField, passwordField, planField, submitBtn)

  const footerLinks = el('div', undefined, 'vf-auth-card-footer')
  const tryReviewLink = el('a', 'Try a public PR review first →', 'vf-auth-link')
  bindInternalLink(tryReviewLink, '/review', options.onNavigate, signal)
  const backHomeLink = el('a', 'Back to homepage', 'vf-auth-link-muted')
  bindInternalLink(backHomeLink, '/', options.onNavigate, signal)
  footerLinks.append(tryReviewLink, backHomeLink)

  card.append(head, tabs, errorBanner, githubBlock.container, authDivider, form, footerLinks)
  shell.append(card)
  main.append(shell)

  const footer = createPublicFooter({
    signal,
    onNavigate: options.onNavigate,
    fetchImpl: options.fetchImpl,
    probeHealth: options.probeHealth,
  })

  wrapper.append(header, main, footer)

  function showError(message: string): void {
    errorBanner.textContent = message
    errorBanner.hidden = false
  }

  function clearError(): void {
    errorBanner.textContent = ''
    errorBanner.hidden = true
  }

  function syncGitHubHref(): void {
    githubBlock.button.href = buildGitHubAuthStartUrl({
      plan: activeMode === 'signup' ? selectedPlan : 'free',
      next: safeNext,
    })
  }

  function syncPlanUi(): void {
    for (const [id, btn] of planButtons) {
      const selected = id === selectedPlan
      btn.classList.toggle('is-selected', selected)
      btn.setAttribute('aria-checked', selected ? 'true' : 'false')
    }
    syncGitHubHref()
  }

  function syncModeUi(): void {
    const isSignup = activeMode === 'signup'
    updateDocumentTitle()
    titleEl.textContent = isSignup
      ? 'Create your isolated dashboard'
      : 'Sign in to your dashboard'
    subtitleEl.textContent = isSignup
      ? 'Every Veriforge user gets an isolated personal tenant for review history, tracked repositories, and workspace preferences.'
      : 'Access your private review history, tracked repositories, and workspace preferences.'

    loginTab.classList.toggle('is-active', !isSignup)
    loginTab.setAttribute('aria-selected', !isSignup ? 'true' : 'false')
    signupTab.classList.toggle('is-active', isSignup)
    signupTab.setAttribute('aria-selected', isSignup ? 'true' : 'false')

    nameField.hidden = !isSignup
    planField.hidden = !isSignup
    passwordHint.hidden = !isSignup
    passwordInput.autocomplete = isSignup ? 'new-password' : 'current-password'

    submitBtn.textContent = submitting
      ? isSignup
        ? 'Creating personal dashboard…'
        : 'Signing in…'
      : isSignup
        ? 'Create Personal Dashboard'
        : 'Sign In'
    submitBtn.disabled = submitting
    syncPlanUi()
  }

  function switchMode(nextMode: AuthMode): void {
    if (activeMode === nextMode) return
    activeMode = nextMode
    clearError()
    syncModeUi()
    if (typeof window !== 'undefined' && window.history && typeof window.history.replaceState === 'function') {
      const targetHref = buildAuthHref(activeMode, {
        next: safeNext !== '/dashboard' ? safeNext : undefined,
        plan: activeMode === 'signup' ? selectedPlan : undefined,
      })
      window.history.replaceState(null, '', targetHref)
    }
  }

  loginTab.addEventListener('click', () => switchMode('login'), { signal })
  signupTab.addEventListener('click', () => switchMode('signup'), { signal })

  form.addEventListener(
    'submit',
    (event) => {
      event.preventDefault()
      if (submitting) return
      clearError()

      const validation = validateAuthForm(activeMode, {
        email: emailInput.value,
        password: passwordInput.value,
        displayName: nameInput.value,
      })
      if (!validation.ok) {
        showError(validation.error)
        return
      }

      submitting = true
      syncModeUi()

      const request =
        activeMode === 'signup'
          ? signupAccount(
              {
                email: validation.email,
                password: validation.password,
                ...(validation.displayName ? { display_name: validation.displayName } : {}),
                plan: selectedPlan,
              },
              { fetchImpl: options.fetchImpl, signal },
            )
          : loginAccount(
              {
                email: validation.email,
                password: validation.password,
              },
              { fetchImpl: options.fetchImpl, signal },
            )

      void request
        .then((user) => {
          if (signal.aborted) return
          submitting = false
          syncModeUi()
          if (options.onAuthenticated) {
            options.onAuthenticated(user, safeNext)
          } else {
            options.onNavigate?.(safeNext)
          }
        })
        .catch((error: unknown) => {
          if (signal.aborted) return
          submitting = false
          syncModeUi()
          showError(authErrorMessage(activeMode, error))
        })
    },
    { signal },
  )

  const initialOAuthError = describeOAuthError(params.get('error'))
  if (initialOAuthError) {
    showError(initialOAuthError)
  }

  syncModeUi()
  root.replaceChildren(wrapper)

  return () => {
    controller.abort()
  }
}

export type MountAuthGateOptions = Readonly<{
  targetPath: string
  routeTitle?: string
  onNavigate?: (path: string) => void
  fetchImpl?: typeof fetch
}>

export function mountAuthGate(
  container: HTMLElement,
  options: MountAuthGateOptions,
): () => void {
  const controller = new AbortController()
  const { signal } = controller
  const safeTarget = sanitizeNextPath(options.targetPath, '/dashboard')

  const wrap = el('div', undefined, 'vf-auth-gate-wrap')
  const card = el('section', undefined, 'vf-auth-gate-card')
  card.setAttribute('aria-label', 'Authentication required')

  const pill = el('span', undefined, 'vf-auth-isolation-pill')
  const dot = el('span', undefined, 'vf-auth-isolation-dot')
  dot.setAttribute('aria-hidden', 'true')
  pill.append(dot, document.createTextNode('1 User = 1 Isolated Dashboard'))

  const heading = el(
    'h1',
    options.routeTitle
      ? `Sign in to open ${options.routeTitle}`
      : 'Sign in to access your personal workspace',
  )
  const copy = el(
    'p',
    'Create a free Veriforge account or sign in to unlock your isolated dashboard, saved review history, tracked repositories, and workspace tools.',
  )

  const githubBlock = createGitHubAuthBlock({
    href: buildGitHubAuthStartUrl({ plan: 'free', next: safeTarget }),
    noteId: 'vf-auth-gate-github-note',
    extraButtonClass: 'vf-auth-gate-github-btn',
    fetchImpl: options.fetchImpl,
    signal,
  })
  const divider = createAuthDivider()

  const actions = el('div', undefined, 'vf-auth-gate-actions')
  const signInBtn = el('a', 'Sign In', 'vf-auth-gate-btn vf-auth-gate-btn-primary')
  bindInternalLink(signInBtn, buildAuthHref('login', { next: safeTarget }), options.onNavigate, signal)

  const signUpBtn = el('a', 'Create Account', 'vf-auth-gate-btn vf-auth-gate-btn-secondary')
  bindInternalLink(
    signUpBtn,
    buildAuthHref('signup', { next: safeTarget, plan: 'free' }),
    options.onNavigate,
    signal,
  )
  actions.append(signInBtn, signUpBtn)

  const plgRow = el('div', undefined, 'vf-auth-gate-plg')
  const plgLink = el('a', 'Or try a free public PR review without an account →', 'vf-auth-link')
  bindInternalLink(plgLink, '/review', options.onNavigate, signal)
  plgRow.append(plgLink)

  card.append(pill, heading, copy, githubBlock.container, divider, actions, plgRow)
  wrap.append(card)
  container.replaceChildren(wrap)

  return () => {
    controller.abort()
  }
}
