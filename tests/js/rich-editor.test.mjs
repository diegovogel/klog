/**
 * Tests for the HTML resources/js/components/rich-editor.js saves. Run with
 * `node --test tests/js/rich-editor.test.mjs` (tests/Feature/HttpHelperTest.php
 * runs every file here as part of the PHP suite when Node is installed).
 *
 * The page is a stub: the DOM below has only what the script uses, reads the
 * well-formed HTML of these tests (mostly as Chromium writes it) and styles
 * elements as the pages do. The browser flow "linebreaks" in
 * go/parity/browser/flows.cjs runs the script in a real browser.
 */

import { test } from 'node:test'
import assert from 'node:assert/strict'

const ENTITIES = { '&amp;': '&', '&lt;': '<', '&gt;': '>', '&quot;': '"', '&nbsp;': '\u00a0' }
const decode = text => text.replace(/&(amp|lt|gt|quot|nbsp);/g, entity => ENTITIES[entity])
const encode = text => text.replace(/[&<>\u00a0]/g, c => Object.keys(ENTITIES).find(entity => ENTITIES[entity] === c))

class Text {
    nodeType = 3
    constructor (data) { this.data = data }
    get textContent () { return this.data }
    get outerHTML () { return encode(this.data) }
}

class Element {
    nodeType = 1
    childNodes = []
    parentNode = null

    constructor (name, attributes = {}) {
        this.nodeName = name.toUpperCase()
        this.attributes = attributes
    }

    addEventListener () {}
    cloneNode () { return new Element(this.nodeName, { ...this.attributes }) }

    append (...nodes) {
        for (const node of nodes) {
            node.parentNode = this
            this.childNodes.push(node)
        }
    }

    get textContent () { return this.childNodes.map(node => node.textContent ?? '').join('') }

    get innerHTML () { return this.childNodes.map(node => node.outerHTML).join('') }

    set innerHTML (html) {
        this.childNodes = []
        let parent = this

        for (const [token, closing, name, attributes] of html.matchAll(/<!--.*?-->|<(\/?)(\w+)((?:\s+[\w-]+="[^"]*")*)\s*>|[^<]+/gs)) {
            if (token.startsWith('<!--')) {
                parent.append({ nodeType: 8, outerHTML: token })
            } else if (!name) {
                parent.append(new Text(decode(token)))
            } else if (closing) {
                parent = parent.parentNode
            } else {
                const pairs = [...attributes.matchAll(/([\w-]+)="([^"]*)"/g)].map(([, key, value]) => [key, decode(value)])
                const element = new Element(name, Object.fromEntries(pairs))
                parent.append(element)
                if (!['BR', 'HR', 'IMG'].includes(element.nodeName)) parent = element
            }
        }
    }

    get outerHTML () {
        const name = this.nodeName.toLowerCase()
        const attributes = Object.entries(this.attributes).map(([key, value]) => ` ${key}="${encode(value)}"`).join('')
        return ['br', 'hr', 'img'].includes(name) ? `<${name}${attributes}>` : `<${name}${attributes}>${this.innerHTML}</${name}>`
    }
}

// What getComputedStyle says of the elements on the create page: display,
// margin above, margin below and white-space. The stub inherits nothing, and
// takes `float` and `position` from a style attribute.
const STYLES = {
    DIV: ['block'],
    P: ['block', 0, 16],
    H1: ['block', 40, 16],
    H2: ['block', 42, 16],
    UL: ['block', 0, 16],
    OL: ['block', 0, 16],
    LI: ['list-item', 0, 4],
    HR: ['block', 16, 16],
    PRE: ['block', 0, 16, 'pre'],
    TABLE: ['table', 0, 16],
    TBODY: ['table-row-group'],
    TR: ['table-row'],
    TD: ['table-cell'],
    STYLE: ['none'],
}

globalThis.getComputedStyle = element => {
    let [display, marginTop = 0, marginBottom = 0, whiteSpace = 'normal'] = STYLES[element.nodeName] ?? ['inline']

    const margins = { marginTop: `${marginTop}px`, marginBottom: `${marginBottom}px` }
    const style = { display, ...margins, whiteSpace, cssFloat: 'none', position: 'static' }

    for (const declaration of (element.attributes.style ?? '').split(';')) {
        const [property, value] = declaration.split(':').map(part => part.trim())
        if (!value) continue
        const key = property === 'float' ? 'cssFloat' : property.replace(/-(\w)/g, (_, letter) => letter.toUpperCase())
        style[key] = value
    }

    return style
}

const content = new Element('div')
const textarea = { value: '' }
let submit

const form = { addEventListener: (type, listener) => { if (type === 'submit') submit = listener } }
const editor = {
    querySelector: selector => ({
        '[data-editor-toolbar]': new Element('div'),
        '[data-editor-content]': content,
        'textarea[name="content"]': textarea,
    })[selector],
    closest: () => form,
}

globalThis.document = {
    querySelectorAll: () => [editor],
    createElement: name => new Element(name),
    createTextNode: data => new Text(data),
}

await import('../../resources/js/components/rich-editor.js')

/** What a submit puts in the textarea for an editor holding this HTML. */
function submitted (html) {
    content.innerHTML = html
    submit()
    return textarea.value
}

/**
 * Checks what is saved, and that the saved HTML is saved unchanged when it is
 * in the editor again, as after a validation error.
 */
function saves (html, want) {
    assert.equal(submitted(html), want, `saving ${JSON.stringify(html)}`)
    assert.equal(submitted(want), want, `saving ${JSON.stringify(want)} again`)
}

test('Enter starts a new line, after bare text or a block', () => {
    saves('a<div>b</div>', 'a<br>b')
    saves('<div>a</div><div>b</div>', 'a<br>b')
    saves('a<div>b</div><div>c</div>', 'a<br>b<br>c')
})

test('an empty line is one blank line', () => {
    saves('a<div><br></div><div>b</div>', 'a<br><br>b')
    saves('a<div><br></div><div><br></div><div>b</div>', 'a<br><br><br>b')
})

test('Shift+Enter is one break', () => {
    saves('a<br>b', 'a<br>b')
    saves('a<br><br>b', 'a<br><br>b')
    // The last <br> of a block only holds its line open.
    saves('<div>a<br></div><div>b</div>', 'a<br>b')
    saves('<div>a<br><br></div><div>b</div>', 'a<br><br>b')
    saves('a<br><div>b</div>', 'a<br>b')
})

test('a margin beside an empty line adds no blank line to it', () => {
    saves('<p>a</p><p><br></p><p>b</p>', 'a<br><br>b')
    saves('<p>a</p><br><p>b</p>', 'a<br><br>b')
    saves('<p>a</p><p><br></p><p><br></p><p>b</p>', 'a<br><br><br>b')
})

test('a block with only a no-break space is an empty line', () => {
    // Word's empty paragraph.
    saves('<p>a</p><p><span>&nbsp;</span></p><p><b>b</b></p>', 'a<br><br><strong>b</strong>')
    saves('<div>a</div><div>&nbsp;</div><div>b</div>', 'a<br><br>b')
    saves('<div><p>a</p><p>&nbsp;</p></div><p>b</p>', 'a<br><br>b')
})

test('a floated or positioned span stays in its line', () => {
    const span = (style, text) => `<span style="display:block;${style}">${text}</span>`

    saves(`${span('float:left', 'D')}rop cap`, 'Drop cap')
    saves(`Price${span('position:absolute', ' (new tab)')} today`, 'Price (new tab) today')
    saves(`a${span('position:fixed', 'b')}c`, 'abc')
    saves(`a${span('', 'b')}c`, 'a<br>b<br>c')
})

test('the start and end of the text get no breaks', () => {
    saves('a<br><br>', 'a')
    saves('a<div><br></div>', 'a')
    saves('<div><br></div><div>a</div>', 'a')
    saves('<p>a</p>', 'a')
    saves('<h2>a</h2><hr>', 'a')
})

test('blocks inside blocks do not double breaks', () => {
    saves('<div><div>a</div></div><div><div><div>b</div></div></div>', 'a<br>b')
    saves('a<div><div><br></div></div><div>b</div>', 'a<br><br>b')
})

test('bold, italic and links keep their formatting on both sides of a break', () => {
    saves(
        '<b>x</b><div><b>y</b></div><div><b><br></b></div><div><i>z</i></div>',
        '<strong>x</strong><br><strong>y</strong><br><br><em>z</em>',
    )
    saves('<b>x<br>y</b>', '<strong>x<br>y</strong>')
    saves('<i><div>x</div><div>y</div></i>', '<em>x<br>y</em>')
    saves('<div><strong>x<br></strong></div><div>y</div>', '<strong>x</strong><br>y')
    saves(
        '<a href="https://example.com/">x<br>y</a>',
        '<a href="https://example.com/">x<br>y</a>',
    )
    saves(
        '<div><a href="https://example.com/">x</a></div><div><a href="https://example.com/">y</a></div>',
        '<a href="https://example.com/">x</a><br><a href="https://example.com/">y</a>',
    )
    saves('<b><i>x</i><div><i>y</i></div></b>', '<strong><em>x</em><br><em>y</em></strong>')
})

test('pasted headings, paragraphs and lists keep their lines', () => {
    saves(
        '<h1>Head</h1><p>One</p><p>Two</p><ul><li>x</li><li>y<ul><li>z</li></ul></li></ul><div>end</div>',
        'Head<br><br>One<br><br>Two<br><br>x<br>y<br>z<br><br>end',
    )
    saves('a<h2>b</h2>c', 'a<br><br>b<br><br>c')
    // No blank line above a paragraph: it has no margin there.
    saves('a<p>b</p>', 'a<br>b')
    saves('a<hr>b', 'a<br><br>b')
})

test('a pasted element with its margins taken off leaves no blank line', () => {
    const p = text => `<p style="margin-top:0pt;margin-bottom:0pt;"><span style="white-space:pre-wrap;">${text}</span></p>`

    saves(`<span>${p('One')}<br>${p('Two')}</span>`, 'One<br><br>Two')
})

test('a pasted table has a row on each line', () => {
    saves(
        '<table><tbody><tr><td>a</td><td>b</td></tr><tr><td><p>c</p></td><td></td><td><p>d</p></td></tr></tbody></table>',
        'a b<br>c d',
    )
    saves('<table><tbody><tr><td><br></td><td>a</td></tr><tr><td><b>b</b></td><td><br></td><td><i>c</i></td></tr></tbody></table>',
        'a<br><strong>b</strong> <em>c</em>')
    saves('<table><tbody><tr><td><div>a</div><div>b</div></td><td>c</td></tr></tbody></table>', 'a<br>b c')
})

test('what a table row does not show joins no lines', () => {
    saves(
        '<table><tbody><tr><td>a</td></tr><tr><td style="display:none">h</td><td>b</td></tr></tbody></table>',
        'a<br>b',
    )
    saves(
        '<table><tbody><tr><td>a</td><td><span style="display:none">h</span></td></tr></tbody></table><p>b</p>',
        'a<br><br>b',
    )
})

test('white space between the tags of a preformatted table is not a line', () => {
    const pre = 'style="white-space:pre-wrap"'

    saves(
        `<table ${pre}>\n  <tbody ${pre}>\n    <tr ${pre}>\n      <td>a</td>\n      <td>b</td>\n    </tr>\n`
            + `    <tr ${pre}>\n      <td>c</td>\n    </tr>\n  </tbody>\n</table>`,
        'a b<br>c',
    )
})

test('newlines that show are breaks', () => {
    saves('<pre>a\nb\n\nc\n</pre>', 'a<br>b<br><br>c')
    saves('<span style="white-space:pre-wrap">a\nb</span>', 'a<br>b')
    saves('a\nb', 'a\nb')
    // A first or last line of spaces alone would not show on the card.
    saves('<span style="white-space:pre-wrap"> \n\ncode\n\n </span>', 'code')
})

test('an editor without text is empty', () => {
    for (const html of ['', '<br>', '<div><br></div><div><br></div>', '<div><b><br></b></div>', '<p>&nbsp;</p><p> </p>']) {
        saves(html, '')
    }
})

test('what is not drawn is not saved', () => {
    saves('<style>p { color: red; }</style>a<!-- b -->', 'a')
    saves('<div>a</div>\n  <div>b</div>', 'a<br>b')
})

test('text stays text, and a space between words stays', () => {
    saves('a &lt;br&gt; &amp;&nbsp; b', 'a &lt;br&gt; &amp;&nbsp; b')
    saves('<b>a</b> <i>b</i>', '<strong>a</strong> <em>b</em>')
    saves('<span style="color: red;">a</span> <font>b</font>', 'a b')
})
