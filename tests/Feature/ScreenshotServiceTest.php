<?php

use App\Services\ScreenshotService;

it('sends every browser request through the proxy, loopback included', function () {
    $args = app(ScreenshotService::class)
        ->browsershot('https://example.com/', '127.0.0.1:4321')
        ->createScreenshotCommand()['options']['args'];

    expect($args)->toContain(
        '--proxy-server=127.0.0.1:4321',
        '--proxy-bypass-list=<-loopback>',
        '--force-webrtc-ip-handling-policy=disable_non_proxied_udp',
    );
});
