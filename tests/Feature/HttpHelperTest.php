<?php

use Illuminate\Support\Facades\Process;
use Symfony\Component\Process\ExecutableFinder;

/**
 * resources/js/lib/http.js replaced axios, and the upload and web clipping
 * scripts depend on the exact shape of what it sends and throws. The JavaScript
 * tests (tests/js/*.test.mjs, Node's built-in runner, no packages) cover it,
 * what web-clippings.js and media-upload.js restore after a failed save, and the
 * HTML rich-editor.js saves. They are run from here to keep them in the one
 * suite that CI runs. CI must have node, so a missing node fails there instead
 * of skipping.
 */
it('passes the fetch helper tests under Node', function () {
    $node = (new ExecutableFinder)->find('node');

    requireTool($node !== null, 'node');

    $result = Process::path(base_path())->timeout(60)->run([$node, '--test', 'tests/js/**/*.test.mjs']);

    expect($result->successful())->toBeTrue($result->output().$result->errorOutput());
});
