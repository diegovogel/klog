/**
 * Tests for the retry rule in resources/js/lib/chunked-upload.js. Run with
 * `node --test tests/js/chunked-upload.test.mjs` (tests/Feature/HttpHelperTest.php
 * runs every file here as part of the PHP suite when Node is installed).
 *
 * fetch is stubbed, and setTimeout runs at once, so a retry costs no waiting.
 */

import { beforeEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { uploadFileChunked } from '../../resources/js/lib/chunked-upload.js'

let chunkCalls
let chunkResponses

globalThis.window = { location: { href: 'https://klog.test/memories/create' } }
globalThis.document = { querySelector: () => null }
globalThis.setTimeout = (callback) => { callback(); return 0 }
globalThis.fetch = async (url) => {
    if (url === '/uploads/init') {
        return json(201, { upload_id: 'abc' })
    }
    chunkCalls++
    const next = chunkResponses.shift() ?? (() => json(200, { complete: true }))

    return next()
}

beforeEach(() => {
    chunkCalls = 0
    chunkResponses = []
})

function json (status, data) {
    return new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } })
}

function upload () {
    return uploadFileChunked(new File(['x'], 'a.jpg', { type: 'image/jpeg' }), {
        initUrl: '/uploads/init',
        chunkUrl: (id) => `/uploads/${id}/chunk`,
    })
}

for (const status of [400, 403, 404, 413, 419, 422]) {
    test(`a ${status} on a chunk is final: one attempt, and the server's error reaches the caller`, async () => {
        chunkResponses = [() => json(status, { message: `status ${status}` })]

        await assert.rejects(upload(), (err) => err.response?.status === status)
        assert.equal(chunkCalls, 1)
    })
}

for (const status of [408, 429, 500, 503]) {
    test(`a ${status} on a chunk is retried`, async () => {
        chunkResponses = [() => json(status, { message: 'try again' })]

        assert.equal(await upload(), 'abc')
        assert.equal(chunkCalls, 2)
    })
}

test('a network error is retried', async () => {
    chunkResponses = [() => { throw new TypeError('fetch failed') }]

    assert.equal(await upload(), 'abc')
    assert.equal(chunkCalls, 2)
})

test('a chunk that keeps failing is tried four times, then its error reaches the caller', async () => {
    chunkResponses = Array.from({ length: 4 }, () => () => json(500, { message: 'Server Error' }))

    await assert.rejects(upload(), (err) => err.response?.status === 500)
    assert.equal(chunkCalls, 4)
})
