/**
 * Small fetch wrapper for same-origin AJAX calls.
 *
 * Every request sends the session cookie (same-origin only), the
 * X-Requested-With header Laravel uses to detect AJAX, and the CSRF token
 * from the page's <meta name="csrf-token"> tag when there is one.
 *
 * A call resolves with { status, data }, where data is the parsed JSON body
 * (or the raw text when the body is not JSON). A response outside 200-299
 * rejects with an HttpError that carries the same two values as
 * err.response.status and err.response.data. A cancelled request rejects with
 * the browser's own AbortError, and a network failure with its TypeError.
 */

export class HttpError extends Error {
    constructor (response) {
        super(`Request failed with status code ${response.status}`)
        this.name = 'HttpError'
        this.response = response
    }
}

/**
 * @param {string} url
 * @param {object} [options]
 * @param {object} [options.params] - Query parameters (null and undefined values are skipped)
 * @param {AbortSignal} [options.signal] - For cancellation
 */
export function get (url, { params, signal } = {}) {
    return request('GET', url, { params, signal })
}

/**
 * @param {string} url
 * @param {object|FormData} [body] - A plain object is sent as JSON, FormData is sent untouched
 * @param {object} [options]
 * @param {AbortSignal} [options.signal] - For cancellation
 */
export function post (url, body, { signal } = {}) {
    return request('POST', url, { body, signal })
}

/**
 * @param {string} url
 * @param {object} [options]
 * @param {AbortSignal} [options.signal] - For cancellation
 */
export function del (url, { signal } = {}) {
    return request('DELETE', url, { signal })
}

async function request (method, url, { params, body, signal } = {}) {
    const headers = {
        Accept: 'application/json, text/plain, */*',
        'X-Requested-With': 'XMLHttpRequest',
    }

    const csrfToken = document.querySelector('meta[name="csrf-token"]')
    if (csrfToken) {
        headers['X-CSRF-TOKEN'] = csrfToken.content
    }

    const init = { method, headers, signal, credentials: 'same-origin' }

    if (body instanceof FormData) {
        // No Content-Type here: the browser adds it with the multipart boundary.
        init.body = body
    } else if (body !== undefined) {
        headers['Content-Type'] = 'application/json'
        init.body = JSON.stringify(body)
    }

    const response = await fetch(withParams(url, params), init)
    const result = { status: response.status, data: parseBody(await response.text()) }

    if (!response.ok) {
        throw new HttpError(result)
    }

    return result
}

function withParams (url, params) {
    if (!params) {
        return url
    }

    const target = new URL(url, window.location.href)
    for (const [key, value] of Object.entries(params)) {
        if (value !== null && value !== undefined) {
            target.searchParams.append(key, value)
        }
    }

    return target.toString()
}

function parseBody (text) {
    try {
        return JSON.parse(text)
    } catch {
        return text
    }
}
