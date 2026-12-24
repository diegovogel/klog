/**
 * Minimal rich text editor using contenteditable.
 * Supports bold (<strong>), italic (<em>), and links (<a>).
 *
 * Usage: Add data-rich-editor to a wrapper element containing:
 *   - [data-editor-toolbar] with buttons: [data-command="bold|italic|link"]
 *   - [data-editor-content] (the contenteditable area)
 *   - a hidden <textarea name="content"> to sync HTML into
 */

/** The formatting that is saved, by the element that draws it. */
const FORMATS = { B: 'strong', STRONG: 'strong', I: 'em', EM: 'em', A: 'a' }

/** A margin of this many pixels or more shows as a blank line. */
const BLANK_LINE_MARGIN = 8

/**
 * The editor's content as the HTML that is saved: text, <br>, <strong>, <em>
 * and <a>. Browsers mark lines with block elements (<div>, <p>, <li>...), which
 * the server strips, so every line end has to become a <br>. The computed style
 * says what is a block and what leaves a blank line, so the saved lines are the
 * ones the editor shows, whatever was pasted. An editor without text is ''.
 */
function editorHtml (content) {
    const saved = document.createElement('div')
    const formats = [] // the formatting around the walk, outermost first
    let breaks = 0 // line ends not written yet: none at the start or end is saved
    let spaced = false // a margin asks for a blank line before the next text
    let midLine = false
    let joinCell = false
    let writes = 0

    function write (text) {
        let parent = saved
        let depth = 0
        while (formats[depth]?.copy) parent = formats[depth++].copy

        if (joinCell) {
            parent.append(document.createTextNode(' '))
        } else if (saved.childNodes.length) {
            // An empty line beside a margin is that blank line, not one more.
            const ends = Math.max(breaks, spaced ? 2 : 0)
            for (let i = 0; i < ends; i++) parent.append(document.createElement('br'))
        }
        breaks = 0
        spaced = false
        joinCell = false
        midLine = true
        writes++

        // Formatting starts at its first text, after the line ends before it.
        for (const format of formats.slice(depth)) {
            format.copy = format.create()
            parent.append(format.copy)
            parent = format.copy
        }
        parent.append(document.createTextNode(text))
    }

    function lineBreak () {
        breaks++
        midLine = false
    }

    /** Where a block starts or ends. */
    function blockEdge (margin) {
        if (midLine) lineBreak()
        if (parseFloat(margin) >= BLANK_LINE_MARGIN) spaced = true
    }

    function walkText (node) {
        // White space between a table's tags is never drawn, whatever white-space says.
        if (/^(TABLE|COLGROUP|THEAD|TBODY|TFOOT|TR)$/.test(node.parentNode.nodeName) && !node.data.trim()) return

        const preformatted = /^(pre|break-spaces)/.test(getComputedStyle(node.parentNode).whiteSpace)

        for (const [i, line] of (preformatted ? node.data.split('\n') : [node.data]).entries()) {
            if (i > 0) lineBreak()
            // White space alone at the start of a line or cell does not show on the
            // card, preformatted or not.
            const undrawn = (!midLine || joinCell) && /^[ \t\n\r\f]*$/.test(line)
            if (line === '' || undrawn) continue
            write(line)
        }
    }

    /** `before` is what `writes` was when the node's parent was entered. */
    function walk (node, before) {
        if (node.nodeType === 3) return walkText(node)
        if (node.nodeType !== 1) return
        if (node.nodeName === 'BR') return lineBreak()

        const { display, marginTop, marginBottom, cssFloat, position } = getComputedStyle(node)
        if (display === 'none') return

        const cell = display === 'table-cell'
        if (cell) {
            // A row is one line: a cell's first line follows what the row has written.
            if (!node.textContent.trim()) return
            joinCell = writes > before
        }

        // A floated or positioned span (a drop cap, text for screen readers)
        // computes to a block but sits in its line.
        const inLine = node.nodeName === 'SPAN' && (cssFloat !== 'none' || position === 'absolute' || position === 'fixed')
        const block = !cell && !inLine && !/^(inline|contents|ruby)/.test(display)
        const tag = FORMATS[node.nodeName]

        if (block) blockEdge(marginTop)
        if (tag) formats.push({ create: () => tag === 'a' ? node.cloneNode(false) : document.createElement(tag) })
        // A block with only a no-break space to show, as Word writes an empty
        // paragraph, is an empty line.
        if (block && node.textContent.includes('\u00a0') && !node.textContent.trim()) {
            lineBreak()
        } else {
            const start = writes
            node.childNodes.forEach(child => walk(child, start))
        }
        if (tag) formats.pop()
        if (block) blockEdge(marginBottom)
        if (cell) joinCell = false
    }

    content.childNodes.forEach(node => walk(node, 0))

    return saved.textContent.trim() ? saved.innerHTML : ''
}

document.querySelectorAll('[data-rich-editor]').forEach(editor => {
    const toolbar = editor.querySelector('[data-editor-toolbar]')
    const content = editor.querySelector('[data-editor-content]')
    const textarea = editor.querySelector('textarea[name="content"]')

    if (!toolbar || !content || !textarea) return

    // Populate contenteditable from textarea (for old() repopulation)
    if (textarea.value.trim()) {
        content.innerHTML = textarea.value
    }

    // Toolbar button actions
    toolbar.addEventListener('click', e => {
        const button = e.target.closest('[data-command]')
        if (!button) return

        e.preventDefault()
        content.focus()

        const command = button.dataset.command

        if (command === 'link') {
            handleLink(content)
        } else {
            document.execCommand(command)
        }

        updateToolbarState()
    })

    // Update active state on selection change
    content.addEventListener('keyup', updateToolbarState)
    content.addEventListener('mouseup', updateToolbarState)

    // Keyboard shortcuts
    content.addEventListener('keydown', e => {
        if ((e.metaKey || e.ctrlKey) && e.key === 'k') {
            e.preventDefault()
            handleLink(content)
            updateToolbarState()
        }
    })

    // Sync contenteditable HTML into the hidden textarea on form submit
    const form = editor.closest('form')
    if (form) {
        form.addEventListener('submit', () => {
            textarea.value = editorHtml(content)
        })
    }

    function updateToolbarState () {
        toolbar.querySelectorAll('[data-command]').forEach(button => {
            const command = button.dataset.command
            let active

            if (command === 'link') {
                const selection = window.getSelection()
                const anchor = selection.anchorNode?.parentElement?.closest('a')
                active = !!anchor
            } else {
                active = document.queryCommandState(command)
            }

            button.classList.toggle('is-active', active)
            button.setAttribute('aria-pressed', String(active))
        })
    }

    function handleLink (editable) {
        const selection = window.getSelection()
        if (!selection.rangeCount) return

        const range = selection.getRangeAt(0)
        const anchor = selection.anchorNode?.parentElement?.closest('a')

        if (anchor && editable.contains(anchor)) {
            // Remove existing link — unwrap the anchor
            const parent = anchor.parentNode
            while (anchor.firstChild) {
                parent.insertBefore(anchor.firstChild, anchor)
            }
            parent.removeChild(anchor)
            return
        }

        const url = prompt('URL:')
        if (!url) return

        if (range.collapsed) {
            // No selection — insert a new link with the URL as text
            const link = document.createElement('a')
            link.href = url
            link.textContent = url
            link.target = '_blank'
            link.rel = 'noopener noreferrer'
            range.insertNode(link)

            // Move cursor after the link
            range.setStartAfter(link)
            range.collapse(true)
            selection.removeAllRanges()
            selection.addRange(range)
        } else {
            // Wrap the selection in a link
            const link = document.createElement('a')
            link.href = url
            link.target = '_blank'
            link.rel = 'noopener noreferrer'
            range.surroundContents(link)
        }
    }
})
