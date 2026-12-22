<?php

// screenshot_overlay.json: what ScreenshotService does to a page before it
// captures it, for go/internal/clippings: the CSS and script it adds, and
// the window, identity and wait of the browser command it builds. Nothing
// is started.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Services\ScreenshotService;

return golden_script(function (): array {
    $private = fn (string $name): string => (new ReflectionMethod(ScreenshotService::class, $name))->invoke(null);

    config(['klog.screenshots.no_sandbox' => false]);
    $command = app(ScreenshotService::class)
        ->browsershot('https://example.com/', '127.0.0.1:1')
        ->createScreenshotCommand();
    $options = $command['options'];

    return [
        'css' => golden_str($private('overlayHidingCss')),
        'script' => golden_str($private('overlayDismissalScript')),
        'width' => $options['viewport']['width'],
        'height' => $options['viewport']['height'],
        'full_page' => $options['fullPage'],
        'wait_until' => $options['waitUntil'],
        'delay_ms' => $options['delay'],
        'user_agent' => golden_str($options['userAgent']),
        'args' => $options['args'],
    ];
});
