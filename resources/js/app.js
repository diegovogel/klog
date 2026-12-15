import './components/audio-player.js'
import './components/rich-editor.js'
import './components/media-upload.js'
import './components/media-capture.js'
import './components/memory-date-warning.js'
import './components/web-clippings.js'
import './components/child-selector.js'
import './components/tag-input.js'
import './components/confirm-delete.js'
import './components/submit-loading.js'

if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register('/sw.js').catch(() => {})
}
