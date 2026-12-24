// SPDX-License-Identifier: GPL-3.0-or-later
import {test} from 'node:test'
import assert from 'node:assert/strict'
import {readFile} from 'node:fs/promises'
import {Children} from 'react'
import {renderToStaticMarkup} from 'react-dom/server'
import ts from 'typescript'

// Exercise the actual TSX form and its handlers without a browser server.
const source = await readFile(new URL('../src/model-form.tsx', import.meta.url), 'utf8')
const {outputText} = ts.transpileModule(source, {compilerOptions:{jsx:ts.JsxEmit.ReactJSX, module:ts.ModuleKind.ESNext, target:ts.ScriptTarget.ES2022}})
const moduleText = outputText.replace(/from "([^"]+)"|from '([^']+)'/g, (_, a, b) => `from ${JSON.stringify(import.meta.resolve(a ?? b))}`)
const {ModelForm, modelForm} = await import(`data:text/javascript;base64,${Buffer.from(moduleText).toString('base64')}`)

function find(node, predicate) {
  if (predicate(node)) return node
  for (const child of Children.toArray(node?.props?.children)) {
    const match = find(child, predicate)
    if (match) return match
  }
}

function editor(text) {
  let invalid = {}
  const form = () => ModelForm({ast:modelForm(text), text, invalid, setInvalid:v => {invalid = v}, onChange:v => {text = v}, disabled:false})
  const input = (name, group) => {
    const tree = group ? find(form(), n => n.type === 'fieldset' && find(n.props.children[0], c => c.type === 'legend' && c.props.children === group)) : form()
    const label = find(tree, n => n.type === 'label' && n.props.children[0] === name)
    assert.ok(label, `missing ${name} in ${group ?? 'form'}`)
    return find(label, n => n.type === 'input' || n.type === 'textarea').props
  }
  return {input, markup:() => renderToStaticMarkup(form()), text:() => text, change:(name, value, group) => input(name, group).onChange({target:{value}})}
}

test('verifier and whole-session byte limit round trip without rewriting legacy planner TOML', () => {
  const base = '# retain root comment\nunknown = 0xFFFF_FFFF_FFFF_FFFF\n[writer]\nmodel = "fixture" # retain inline comment\n\n[planner] # legacy\nmodel = "old-plan"\nadvanced_example = true\n'
  const e = editor(base)
  const verifier = 'Evidence verifier (optional)', limit = 'Whole-session input limit (bytes)'
  assert.match(e.markup(), /Legacy evidence mode selected/)
  assert.doesNotMatch(e.markup(), /planner/i)
  assert.equal(e.input('Model name', verifier).value, '')
  assert.equal(e.input(limit).value, '')
  e.change('Model name', 'verify-fixture', verifier)
  assert.match(e.markup(), /Whole-session mode selected/)
  assert.doesNotMatch(e.markup(), /planner/i)
  assert.match(e.text(), /\[verifier\]\nmodel = "verify-fixture"/)
  const endpoint = 'https://example.invalid/v1/chat/completions'
  e.change('Endpoint URL', endpoint, verifier)
  assert.equal(e.input('Endpoint URL', verifier).value, endpoint)
  e.change('Additional prompt', 'Keep facts.\nUse "quotes".', verifier)
  assert.equal(e.input('Additional prompt', verifier).value, 'Keep facts.\nUse "quotes".')
  assert.ok(e.text().startsWith(base))
  e.change(limit, '123456')
  assert.ok(e.text().startsWith(`whole_input_bytes = 123456\n${base}`))
  const saved = e.text()
  for (const value of ['-1', '3.5', '9007199254740992']) {
    e.change(limit, value)
    assert.equal(e.text(), saved)
    assert.equal(e.input(limit)['aria-invalid'], true)
  }
  e.change(limit, '')
  assert.equal(e.input(limit)['aria-invalid'], undefined)
  assert.equal(e.text(), saved.replace('whole_input_bytes = 123456', ''))
  assert.ok(modelForm(e.text()))
})

test('edits to existing routes retain comments, credential references and unrecognized keys', () => {
  const source = 'whole_input_bytes = 123456 # budget\n[verifier]\nmodel = "old" # retain\ncredential_env = "SYNTHETIC_REFERENCE"\nunknown = [1, 2]\n[planner]\nmodel = "unchanged"\n'
  const e = editor(source)
  assert.equal(e.input('Whole-session input limit (bytes)').value, '123456')
  e.change('Model name', 'new', 'Evidence verifier (optional)')
  assert.equal(e.text(), source.replace('"old"', '"new"'))
  assert.match(e.markup(), /Whole-session mode selected/)
  const inline = editor('verifier = {model = "fixture"}\n')
  assert.match(inline.markup(), /Whole-session mode selected/)
  assert.equal(inline.input('Model name', 'Evidence verifier (optional)').disabled, true)
})
