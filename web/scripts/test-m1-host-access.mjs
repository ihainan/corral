import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const logicPath = fileURLToPath(new URL('../src/pages/m1HostAccessLogic.ts', import.meta.url))
const logicSrc = readFileSync(logicPath, 'utf8')
const { outputText } = ts.transpileModule(logicSrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  computeHostAccessBadge,
  countDownstreamHosts,
  filterWorkbenchSessions,
  isEphemeralSession,
  isHostKeyConfirmEnabled,
  makeInstallKeyOperationId,
  resolveHostAccessState,
} = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)

// 1. 3-dim access state resolution & jump-host downstream impact count.
{
  const hosts = [
    { id: 1, auth: 'ask', access_state: 'needs_credential', access_reason: 'password_policy', credential_id: null, jump_host_id: null },
    { id: 2, auth: 'key', access_state: 'jump_unavailable', credential_id: 10, jump_host_id: 1 },
    { id: 3, auth: 'key', access_state: 'jump_unavailable', credential_id: 11, jump_host_id: 1 },
    { id: 4, auth: 'key', access_state: 'ready', credential_id: 12, jump_host_id: null, host_key_trusted: true },
  ]
  assert.equal(countDownstreamHosts(1, hosts), 2)
  assert.equal(countDownstreamHosts(4, hosts), 0)

  const jumpBadge = computeHostAccessBadge(hosts[0], hosts)
  assert.equal(jumpBadge.state, 'needs_credential')
  assert.equal(jumpBadge.needsRepair, true)
  assert.equal(jumpBadge.downstreamCount, 2)
  assert.equal(jumpBadge.repairKind, 'switch_key')

  const downBadge = computeHostAccessBadge(hosts[1], hosts)
  assert.equal(downBadge.state, 'jump_unavailable')
  assert.equal(downBadge.needsRepair, true)
  assert.equal(downBadge.repairKind, 'repair_jump')
  assert.equal(downBadge.jumpHostId, 1)

  const readyBadge = computeHostAccessBadge(hosts[3], hosts)
  assert.equal(readyBadge.state, 'ready')
  assert.equal(readyBadge.needsRepair, false)
  assert.equal(readyBadge.repairKind, 'none')

  assert.equal(
    resolveHostAccessState({ auth: 'ask', access_reason: '', credential_id: null }),
    'legacy_ask',
  )
  assert.equal(
    resolveHostAccessState({ auth: 'ask', access_reason: 'password_policy', credential_id: null }),
    'needs_credential',
  )
  assert.equal(
    resolveHostAccessState({ auth: 'key', credential_id: 9, credential_unreadable: true }),
    'credential_unreadable',
  )
}

// 2. Host-key-changed P0 security redline: explicit radio choice required before Confirm is enabled.
{
  assert.equal(isHostKeyConfirmEnabled({ mode: 'first', corraldEnabled: false }), true)
  assert.equal(isHostKeyConfirmEnabled({ mode: 'changed', corraldEnabled: false, keepCorrald: null }), true)
  assert.equal(isHostKeyConfirmEnabled({ mode: 'changed', corraldEnabled: true, keepCorrald: null }), false)
  assert.equal(isHostKeyConfirmEnabled({ mode: 'changed', corraldEnabled: true, keepCorrald: undefined }), false)
  assert.equal(isHostKeyConfirmEnabled({ mode: 'changed', corraldEnabled: true, keepCorrald: false }), true)
  assert.equal(isHostKeyConfirmEnabled({ mode: 'changed', corraldEnabled: true, keepCorrald: true }), true)
  assert.equal(isHostKeyConfirmEnabled({ mode: 'changed', corraldEnabled: true, keepCorrald: true, busy: true }), false)
}

// 3. Ephemeral /t sessions are excluded from workbench agent discovery.
{
  const sessions = [
    { id: 's1', host_id: 5, ephemeral: false },
    { id: 's2', host_id: 0, ephemeral: true },
    { id: 's3', host_id: 0 },
  ]
  assert.equal(isEphemeralSession(sessions[0]), false)
  assert.equal(isEphemeralSession(sessions[1]), true)
  assert.equal(isEphemeralSession(sessions[2]), true)
  assert.deepEqual(
    filterWorkbenchSessions(sessions).map((s) => s.id),
    ['s1'],
  )
}

// 4. Operation ID generation matches server regex ^[A-Za-z0-9_.:-]{1,96}$.
{
  const id1 = makeInstallKeyOperationId()
  const id2 = makeInstallKeyOperationId()
  assert.match(id1, /^[A-Za-z0-9_.:-]{1,96}$/)
  assert.notEqual(id1, id2)
}

// 5. HostKeyDialog enforces radio group for corrald freeze vs rebind, and HostEdit removes ask option.
{
  const dlgSrc = readFileSync(fileURLToPath(new URL('../src/components/HostKeyDialog.tsx', import.meta.url)), 'utf8')
  assert.match(dlgSrc, /role="radiogroup"/)
  assert.match(dlgSrc, /hostkey\.freezeCorrald/)
  assert.match(dlgSrc, /hostkey\.rebindCorrald/)
  assert.match(dlgSrc, /choiceMissing/)

  const editSrc = readFileSync(fileURLToPath(new URL('../src/pages/HostEdit.tsx', import.meta.url)), 'utf8')
  assert.doesNotMatch(editSrc, /\['key', 'password', 'ask'\]/)
  assert.match(editSrc, /host\.passwordMode\.autoKey/)
  assert.doesNotMatch(editSrc, /host\.adhocBtn/)
  assert.doesNotMatch(editSrc, /\/api\/adhoc\/sessions/)
}

console.log('test-m1-host-access: ok')
