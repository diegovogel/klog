/**
 * Tests for the uploads that resources/js/components/media-upload.js restores
 * after a failed save. Run with `node --test tests/js/media-upload.test.mjs`
 * (tests/Feature/HttpHelperTest.php runs every file here as part of the PHP
 * suite when Node is installed).
 *
 * The page is a stub with only what the script uses, and fetch records its calls.
 */

import { test } from 'node:test'
import assert from 'node:assert/strict'

let focused = null
const requests = []

class Element {
    constructor (tag = 'div') {
        this.tag = tag
        this.children = []
        this.listeners = {}
        this.parent = null
        this.dataset = {}
        this.style = {}
        this.className = ''
        this.textContent = ''
        this.value = ''
        this.classList = {
            add: name => this.classList.toggle(name, true),
            remove: name => this.classList.toggle(name, false),
            toggle: (name, on) => {
                const names = new Set(this.className.split(' ').filter(Boolean))
                on ? names.add(name) : names.delete(name)
                this.className = [...names].join(' ')
            },
            contains: name => this.className.split(' ').includes(name),
        }
    }

    appendChild (node) {
        node.parent = this
        this.children.push(node)
    }

    remove () { if (this.parent) this.parent.children = this.parent.children.filter(child => child !== this) }
    replaceWith (node) {
        node.parent = this.parent
        this.parent.children = this.parent.children.map(child => child === this ? node : child)
    }

    cloneNode () {
        return Object.assign(new Element(this.tag), { className: this.className, textContent: this.textContent, title: this.title })
    }

    addEventListener (type, listener) { (this.listeners[type] ??= []).push(listener) }
    click () { for (const listener of this.listeners.click ?? []) listener(new Event('click')) }
    focus () { focused = this }

    /** Every element below this one. */
    below () { return this.children.flatMap(child => [child, ...child.below()]) }

    querySelector (selector) {
        return this.below().find(el => selector.startsWith('.') ? el.classList.contains(selector.slice(1)) : el.tag === selector) ?? null
    }
}

const preview = new Element()
const dropzone = new Element('label')
const counter = Object.assign(new Element('small'), { hidden: true })
const count = new Element('span')

const form = new Element('form')
form.querySelectorAll = () => form.children.filter(el => el.name === 'uploads[]')
const input = Object.assign(new Element('input'), { closest: () => form })

const upload = Object.assign(new Element(), {
    dataset: {
        max: '20',
        uploadInitUrl: '/uploads/init',
        uploadChunkUrl: '/uploads/__ID__/chunk',
        uploadCancelUrl: '/uploads/__ID__',
    },
})

const old = (value, name, type, size) => {
    const data = Object.assign(new Element('data'), { value, dataset: { name, type, size } })
    upload.appendChild(data)
    return data
}
const restored = [
    old('id-memo', 'memo.m4a', 'audio/mp4', '700'),
    old('id-photo', '"beach" <1>.jpg', 'image/jpeg', '5000'),
    old('id-clip', 'clip.mp4', 'video/mp4', '9000'),
]

upload.querySelector = selector => ({
    '[data-media-upload-input]': input,
    '[data-media-upload-preview]': preview,
    '[data-media-upload-dropzone]': dropzone,
    '[data-media-upload-counter]': counter,
    '[data-media-upload-count]': count,
})[selector]
upload.querySelectorAll = () => restored

globalThis.document = {
    querySelectorAll: () => [upload],
    querySelector: () => null,
    createElement: tag => new Element(tag),
}
const stored = new Map()
const sessionStorage = { getItem: key => stored.get(key) ?? null, setItem: (key, value) => stored.set(key, value) }
const pageshow = []
globalThis.window = {
    addEventListener: (type, listener) => { if (type === 'pageshow') pageshow.push(listener) },
    sessionStorage,
    location: { href: 'https://klog.test/memories/create' },
}
globalThis.fetch = async (url, init) => {
    requests.push(`${init.method} ${url}`)
    return { ok: true, status: 200, text: async () => '{}' }
}

await import('../../resources/js/components/media-upload.js')

const names = () => preview.children.map(item => item.querySelector('.media-upload__info').textContent)
const submitted = () => {
    for (const listener of form.listeners.submit) listener({ preventDefault: () => assert.fail('the save waits') })
    return form.querySelectorAll().map(el => el.value)
}

test('finished uploads come back uploaded, in order, with an icon and no request', () => {
    assert.deepEqual(names(), ['memo.m4a', '"beach" <1>.jpg', 'clip.mp4'])
    assert.deepEqual(preview.children.map(item => item.classList.contains('is-uploaded')), [true, true, true])
    assert.deepEqual(preview.children.map(item => item.querySelector('.media-upload__icon').textContent), ['\u266B', '\uD83D\uDDBC', '\u25B6'])
    assert.equal(preview.querySelector('img'), null)
    assert.equal(preview.querySelector('video'), null)
    assert.equal(counter.hidden, false)
    assert.equal(count.textContent, 3)
    assert.equal(upload.children.length, 0)
    assert.equal(focused, null)
    assert.deepEqual(requests, [])
})

test('restored uploads are submitted again', () => {
    assert.deepEqual(submitted(), ['id-memo', 'id-photo', 'id-clip'])
})

test('removing a restored upload cancels it and leaves it out of the save', () => {
    preview.children[1].querySelector('.media-upload__remove').click()

    assert.deepEqual(names(), ['memo.m4a', 'clip.mp4'])
    assert.equal(count.textContent, 2)
    assert.deepEqual(requests, ['DELETE /uploads/id-photo'])
    assert.deepEqual(submitted(), ['id-memo', 'id-clip'])
})

test('a copy of the page that Back rebuilds leaves out the removed upload', async () => {
    preview.children = []
    old('id-memo', 'memo.m4a', 'audio/mp4', '700')
    old('id-photo', '"beach" <1>.jpg', 'image/jpeg', '5000')
    restored.splice(0, restored.length, ...upload.children)

    await import('../../resources/js/components/media-upload.js?back')

    assert.deepEqual(names(), ['memo.m4a'])
})

test('a copy of the page that the browser kept whole drops an upload removed on another one', () => {
    // Removed on a later page of this tab.
    stored.set('removedUploads', JSON.stringify(['id-photo', 'id-memo']))
    requests.length = 0

    for (const listener of pageshow) listener({ persisted: false })
    assert.deepEqual(names(), ['memo.m4a'])

    for (const listener of pageshow) listener({ persisted: true })
    assert.deepEqual(names(), [])
    assert.equal(counter.hidden, true)
    assert.deepEqual(submitted(), [])
    assert.deepEqual(requests, [])
})
