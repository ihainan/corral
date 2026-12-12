import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

const spSrc = readFileSync(fileURLToPath(new URL('../src/terminal/structuredPermLogic.ts', import.meta.url)), 'utf8')
const spUrl = toDataUrl(spSrc)
const sp = await import(spUrl)

const ocSrc = readFileSync(fileURLToPath(new URL('../src/terminal/opencodePermLogic.ts', import.meta.url)), 'utf8').replace(
  /from '\.\/structuredPermLogic'/g,
  `from '${spUrl}'`,
)
const oc = await import(toDataUrl(ocSrc))

// 1. OpenCode permission parsing & screen-card suppression.
const permReq = {
  id: 'oc:perm:p1',
  agent_kind: 'opencode',
  kind: 'permission',
  tool_name: 'shell',
  tool_input: {
    request_id: 'p1',
    action: 'shell',
    resources: ['git status', 'git diff'],
    save: ['git *'],
    message: 'Check workspace status',
  },
  created_at_ms: 1700000000000,
  expires_at_ms: 0,
}

assert.equal(oc.isOpenCodePermissionRequest(permReq), true)
assert.equal(oc.isOpenCodePermissionRequest({ id: 'c1', tool_name: 'Bash', created_at_ms: 1, expires_at_ms: 2 }), false)
assert.equal(sp.shouldSuppressScreenCard([permReq]), true)
assert.equal(sp.shouldSuppressScreenCard([permReq], undefined, new Set(['oc:perm:p1'])), false)
assert.equal(sp.shouldSuppressScreenCard([]), false)

const parsedPerm = oc.parseOpenCodePermission(permReq)
assert.deepEqual(parsedPerm, {
  requestId: 'p1',
  action: 'shell',
  resources: ['git status', 'git diff'],
  save: ['git *'],
  message: 'Check workspace status',
})
assert.equal(oc.parseOpenCodeForm(permReq), null)

// 2. OpenCode form parsing: string (options + custom), number, integer, boolean, multiselect (options + custom), when, hidden.
const formReq = {
  id: 'oc:form:f1',
  agent_kind: 'opencode',
  kind: 'form',
  tool_name: 'opencode_form',
  tool_input: {
    form_id: 'f1',
    title: 'Release config',
    fields: [
      {
        key: 'env',
        title: 'Environment',
        type: 'string',
        required: true,
        options: [
          { value: 'staging', label: 'Staging', description: 'Pre-prod' },
          { value: 'prod', label: 'Production' },
        ],
        custom: true,
        default: 'staging',
      },
      {
        key: 'replicas',
        title: 'Replicas',
        type: 'integer',
        required: true,
        minimum: 1,
        maximum: 10,
        default: 2,
      },
      {
        key: 'ratio',
        title: 'Canary ratio',
        type: 'number',
        minimum: 0,
        maximum: 1,
      },
      {
        key: 'dryRun',
        title: 'Dry run',
        type: 'boolean',
        required: true,
        default: false,
      },
      {
        key: 'tags',
        title: 'Tags',
        type: 'multiselect',
        required: true,
        minItems: 1,
        maxItems: 3,
        options: [
          { value: 'fast', label: 'Fast' },
          { value: 'safe', label: 'Safe' },
        ],
        custom: true,
        default: ['fast'],
      },
      {
        key: 'prodTicket',
        title: 'Prod ticket',
        type: 'string',
        required: true,
        when: [{ key: 'env', op: 'eq', value: 'prod' }],
      },
      {
        key: 'secretFlag',
        type: 'string',
        hidden: true,
        default: 'v2',
      },
    ],
  },
  created_at_ms: 1700000000000,
  expires_at_ms: 0,
}

assert.equal(sp.shouldSuppressScreenCard([formReq]), true)
const form = oc.parseOpenCodeForm(formReq)
assert.ok(form)
assert.equal(form.formId, 'f1')
assert.equal(form.title, 'Release config')
assert.equal(form.fields.length, 7)
assert.equal(oc.formHasExternalField(form.fields), false)

const draft = oc.createOpenCodeFormDraft(form.fields)
assert.equal(draft.values.env, 'staging')
assert.equal(draft.values.replicas, 2)
assert.equal(draft.rawNumbers.replicas, '2')
assert.equal(draft.values.dryRun, false)
assert.deepEqual(draft.values.tags, ['fast'])

// When env === 'staging', prodTicket is hidden by `when`, and secretFlag is hidden by `hidden: true`.
const visibleStaging = oc.visibleOpenCodeFormFields(form.fields, draft.values)
assert.deepEqual(
  visibleStaging.map((f) => f.key),
  ['env', 'replicas', 'ratio', 'dryRun', 'tags'],
)
assert.equal(oc.isSinglePickOpenCodeForm(visibleStaging), false)

// Valid submission when env === 'staging' omits inactive prodTicket.
const builtStaging = oc.buildOpenCodeFormAnswer(form.fields, draft)
assert.deepEqual(builtStaging.errors, [])
assert.deepEqual(builtStaging.answer, {
  env: 'staging',
  replicas: 2,
  dryRun: false,
  tags: ['fast'],
  secretFlag: 'v2',
})

// Switching env to 'prod' activates prodTicket and makes it required.
const prodDraft = {
  ...draft,
  values: { ...draft.values, env: 'prod', ratio: 0.25 },
  rawNumbers: { ...draft.rawNumbers, ratio: '0.25' },
}
assert.deepEqual(
  oc.visibleOpenCodeFormFields(form.fields, prodDraft.values).map((f) => f.key),
  ['env', 'replicas', 'ratio', 'dryRun', 'tags', 'prodTicket'],
)
const missingTicket = oc.buildOpenCodeFormAnswer(form.fields, prodDraft)
assert.deepEqual(missingTicket.errors, [{ key: 'prodTicket', code: 'required' }])

// Integer validation rejects non-integer raw input.
const badIntDraft = {
  ...draft,
  values: { ...draft.values, replicas: oc.parseNumberInput('2.5', true) },
  rawNumbers: { ...draft.rawNumbers, replicas: '2.5' },
}
const badInt = oc.buildOpenCodeFormAnswer(form.fields, badIntDraft)
assert.deepEqual(badInt.errors, [{ key: 'replicas', code: 'invalid_integer' }])

// Multiselect toggle & custom value updates.
const toggled = oc.toggleOpenCodeMultiselect(['fast'], 'safe')
assert.deepEqual(toggled, ['fast', 'safe'])
const withCustom = oc.setOpenCodeMultiselectCustom(toggled, '', 'urgent')
assert.deepEqual(withCustom, ['fast', 'safe', 'urgent'])
const updatedCustom = oc.setOpenCodeMultiselectCustom(withCustom, 'urgent', 'hotfix')
assert.deepEqual(updatedCustom, ['fast', 'safe', 'hotfix'])
const clearedCustom = oc.setOpenCodeMultiselectCustom(updatedCustom, 'hotfix', '')
assert.deepEqual(clearedCustom, ['fast', 'safe'])

// 3. Single-pick form detection (sole boolean or closed string options).
const singleBool = oc.parseOpenCodeForm({
  id: 'oc:form:fb',
  agent_kind: 'opencode',
  kind: 'form',
  tool_name: 'opencode_form',
  tool_input: { form_id: 'fb', title: 'Proceed?', fields: [{ key: 'go', type: 'boolean', required: true }] },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(singleBool)
assert.equal(oc.isSinglePickOpenCodeForm(oc.visibleOpenCodeFormFields(singleBool.fields, {})), true)

// 4. External field marks form for terminal handling and blocks web submission.
const extReq = {
  id: 'oc:form:fext',
  agent_kind: 'opencode',
  kind: 'form',
  tool_name: 'opencode_form',
  tool_input: {
    form_id: 'fext',
    title: 'Authenticate',
    fields: [{ key: 'oauth', type: 'external', url: 'https://example.com/oauth', title: 'Sign in' }],
  },
  created_at_ms: 1,
  expires_at_ms: 0,
}
const extForm = oc.parseOpenCodeForm(extReq)
assert.ok(extForm)
assert.equal(oc.formHasExternalField(extForm.fields), true)
const extBuild = oc.buildOpenCodeFormAnswer(extForm.fields, oc.createOpenCodeFormDraft(extForm.fields))
assert.deepEqual(extBuild.errors, [{ key: 'oauth', code: 'external' }])

// 5. Shared expiry, submit error classification, strict integer parsing, and per-request draft keys.
assert.equal(
  sp.isPermissionRequestHeld({ ...permReq, expires_at_ms: 1000 }, 1000),
  false,
)
assert.equal(
  sp.isPermissionRequestHeld({ ...permReq, expires_at_ms: 2000, remaining_ms: 0 }, 1000),
  false,
)
assert.equal(oc.openCodePermDeadlineMs({ ...permReq, expires_at_ms: 5000, remaining_ms: 1200 }, 1000), 2200)
assert.deepEqual(oc.classifyOpenCodePermSubmitError('already_resolved', 'disconnected'), {
  collapse: true,
  statusKey: 'permHook.oc.disconnected',
  doneReason: 'disconnected',
})
assert.deepEqual(oc.classifyOpenCodePermSubmitError('not_found'), {
  collapse: true,
  statusKey: 'permHook.alreadyElsewhereOrExpired',
  doneReason: 'closed',
})
assert.equal(oc.parseNumberInput('1.0000000000000001', true), undefined)
assert.equal(oc.parseNumberInput('9007199254740993', true), undefined)
assert.equal(oc.parseNumberInput('42', true), 42)
assert.notEqual(oc.openCodeFieldDraftKey('req-1', 'env'), oc.openCodeFieldDraftKey('req-2', 'env'))

// 6. Round-3 regressions (#11 unsafe integer default, #12 save-gated Always allow, #13 single-pick conditional reveal).
assert.equal(oc.openCodePermissionCanAlways(parsedPerm), true)
assert.equal(
  oc.openCodePermissionCanAlways(
    oc.parseOpenCodePermission({ ...permReq, tool_input: { request_id: 'p2', action: 'shell', resources: ['ls'] } }),
  ),
  false,
)
assert.equal(
  oc.openCodePermissionCanAlways(
    oc.parseOpenCodePermission({ ...permReq, tool_input: { request_id: 'p3', action: 'shell', resources: ['ls'], save: ['  '] } }),
  ),
  false,
)

const unsafeDefaultForm = oc.parseOpenCodeForm({
  id: 'oc:form:fint',
  agent_kind: 'opencode',
  kind: 'form',
  tool_name: 'opencode_form',
  tool_input: {
    form_id: 'fint',
    title: 'Big ID',
    fields: [{ key: 'big', type: 'integer', required: true, default: 9007199254740992 }],
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(unsafeDefaultForm)
const unsafeBuild = oc.buildOpenCodeFormAnswer(unsafeDefaultForm.fields, oc.createOpenCodeFormDraft(unsafeDefaultForm.fields))
assert.deepEqual(unsafeBuild.errors, [{ key: 'big', code: 'invalid_integer' }])

const condRevealForm = oc.parseOpenCodeForm({
  id: 'oc:form:fcond',
  agent_kind: 'opencode',
  kind: 'form',
  tool_name: 'opencode_form',
  tool_input: {
    form_id: 'fcond',
    title: 'Confirm with optional note',
    fields: [
      { key: 'enable', type: 'boolean', required: true },
      { key: 'note', type: 'string', required: false, when: [{ key: 'enable', op: 'eq', value: true }] },
    ],
  },
  created_at_ms: 1,
  expires_at_ms: 0,
})
assert.ok(condRevealForm)
const initialVisible = oc.visibleOpenCodeFormFields(condRevealForm.fields, {})
assert.equal(oc.isSinglePickOpenCodeForm(initialVisible), true)
assert.equal(oc.shouldAutoSubmitOpenCodePick(condRevealForm.fields, initialVisible, { enable: true }, 'enable'), false)
assert.equal(oc.shouldAutoSubmitOpenCodePick(condRevealForm.fields, initialVisible, { enable: false }, 'enable'), true)

// 7. Form error summary beside Submit button.
const ocCardSrc = readFileSync(fileURLToPath(new URL('../src/terminal/opencodePermCard.tsx', import.meta.url)), 'utf8')
assert.ok(ocCardSrc.includes("permHook.oc.checkFields"), 'OpenCodePermissionCard must summarize invalid fields next to Submit button')

console.log('opencode perm card logic tests passed')
