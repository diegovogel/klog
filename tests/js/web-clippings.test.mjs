/**
 * Tests for resources/js/components/web-clippings.js. Run with
 * `node --test tests/js/web-clippings.test.mjs` (tests/Feature/HttpHelperTest.php
 * runs every file here as part of the PHP suite when Node is installed).
 *
 * The page is a stub with only what the script uses, and fetch counts its calls.
 */

import { test } from 'node:test'
import assert from 'node:assert/strict'

let focused = null
let requests = 0

class Element {
    constructor () {
        this.children = []
        this.listeners = {}
        this.attributes = {}
        this.parent = null
        this.dataset = {}
        this.value = ''
        this.className = ''
    }

    append (...nodes) {
        for (const node of nodes) {
            if (node instanceof Element) node.parent = this
            this.children.push(node)
        }
    }

    appendChild (node) { this.append(node) }
    replaceChildren (...nodes) { this.children = []; this.append(...nodes) }
    remove () { if (this.parent) this.parent.children = this.parent.children.filter(child => child !== this) }
    setAttribute (name, value) { this.attributes[name] = value }
    addEventListener (type, listener) { (this.listeners[type] ??= []).push(listener) }
    dispatchEvent (event) { for (const listener of this.listeners[event.type] ?? []) listener(event) }
    click () { this.dispatchEvent(new Event('click')) }
    focus () { focused = this }

    /** Every element below this one with the class. */
    all (className) {
        return this.children.filter(child => child instanceof Element)
            .flatMap(child => [...(child.className.split(' ').includes(className) ? [child] : []), ...child.all(className)])
    }
}

const list = new Element()
const addButton = new Element()
const oldValues = ['https://example.com/kept', 'google.com'].map(value => Object.assign(new Element(), { value }))
const container = Object.assign(new Element(), {
    dataset: { urlCheckUrl: '/url-check' },
    querySelector: selector => ({ '[data-web-clippings-list]': list, '[data-web-clippings-add]': addButton })[selector],
    querySelectorAll: () => oldValues,
})

globalThis.document = {
    querySelectorAll: () => [container],
    querySelector: () => null,
    createElement: () => new Element(),
}
globalThis.window = { location: { href: 'https://klog.test/memories/create' } }
globalThis.fetch = async () => { requests++ }

await import('../../resources/js/components/web-clippings.js')

const inputs = () => list.all('web-clippings__input')

test('typed addresses come back as named rows, without focus or a request', () => {
    assert.deepEqual(inputs().map(input => input.value), ['https://example.com/kept', 'google.com'])
    assert.deepEqual(inputs().map(input => input.attributes['aria-label']), ['Clipping URL', 'Clipping URL'])
    assert.equal(list.all('web-clippings__remove')[0].attributes['aria-label'], 'Remove clipping')
    assert.equal(focused, null)
    assert.equal(requests, 0)
})

test('a restored address that is not a URL yet shows its suggestion at once', () => {
    assert.deepEqual(list.all('web-clippings__suggestion-url').map(code => code.textContent), ['https://google.com'])
})

test('removing a row moves focus to Add Clipping', () => {
    list.all('web-clippings__remove')[0].click()

    assert.deepEqual(inputs().map(input => input.value), ['google.com'])
    assert.equal(focused, addButton)
})
