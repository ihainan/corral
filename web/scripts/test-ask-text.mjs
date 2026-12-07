import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const dataPath = fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url))
const askData = JSON.parse(readFileSync(dataPath, 'utf8'))

const srcPath = fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url))
const rawSrc = readFileSync(srcPath, 'utf8')
// Inline the JSON import and stub ../i18n for standalone Node execution.
const patched = rawSrc
  .replace("import { getLang, t } from '../i18n'", "let _lang = 'zh-CN'; export function __setLang(l) { _lang = l }; const getLang = () => _lang; const t = (k) => k;")
  .replace("import askTextData from './askTextData.json'", `const askTextData = ${JSON.stringify(askData)};`)

const { outputText } = ts.transpileModule(patched, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const mod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
const { choiceText, questionText, lasting, __setLang } = mod

// Chinese mode uses shared askTextData.json rules.
__setLang('zh-CN')
assert.equal(choiceText('Yes, proceed (y)').text, '允许这一次')
assert.equal(choiceText("Yes, and don't ask again for commands that start with `npm test` (p)").text, '允许，以后以 npm test 开头的命令不再问')
assert.equal(choiceText('No, and tell Codex what to do differently (esc)').text, '拒绝，并告诉 Codex 怎么做')
assert.equal(choiceText('No, and tell Claude what to do differently').text, '拒绝，并告诉 Claude 怎么做')
assert.equal(choiceText('Yes, run command').text, '允许运行这条命令')
assert.equal(choiceText('Yes, I trust this folder').text, '是的，信任此文件夹')
assert.equal(choiceText('Yes, and use auto mode').text, '批准，并切到自动模式')
// Preserves `$` in captured command literally without regex replacement distortion.
assert.equal(choiceText("Yes, and don't ask again for commands that start with `echo $PATH` (p)").text, '允许，以后以 echo $PATH 开头的命令不再问')

assert.equal(questionText('Do you want to proceed?'), '要继续吗？')
assert.equal(questionText('Would you like to run the following command?'), '要运行这条命令吗？')
assert.equal(questionText('Do you want to make this edit to internal/web/notify.go?'), '要修改 internal/web/notify.go 吗？')
assert.equal(questionText('Run this command?'), '要运行这条命令吗？')
assert.equal(questionText('Do you trust the contents of this project?'), '你信任这个项目的内容吗？')

// English mode leaves original strings intact.
__setLang('en')
assert.equal(choiceText('Yes, proceed (y)').text, 'Yes, proceed (y)')
assert.equal(questionText('Do you want to proceed?'), 'Do you want to proceed?')

// lasting() classification still works.
assert.equal(lasting('Yes, and switch to auto mode'), 'mode')
assert.equal(lasting("Yes, and don't ask again for: git status"), 'rule')
assert.equal(lasting('Yes'), undefined)

console.log('askText: all tests passed')
