<?php

// expects_json.json: Request::expectsJson() and wantsJson() per header set,
// which ExpectsJSON (go/internal/web) ports. expectsJson() is
// (ajax() && ! pjax() && acceptsAnyContentType()) || wantsJson(), so the
// cases cross Accept values with X-Requested-With and X-PJAX.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Http\Request;

return golden_script(function (): array {
    $accepts = [
        null,
        '',
        '*/*',
        'application/json',
        'application/vnd.api+json',
        'application/problem+json',
        'text/json',
        'text/html',
        'text/html, application/json',
        'application/json, text/html',
        'text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8',
        'application/json;q=0.1, text/html',
        'text/plain, */*;q=0.1',
        '*',
        '*/*;q=0.8',
        'application/*',
        'APPLICATION/JSON',
        'image/webp,*/*',
        'application/jsonx',
        'text/plain+json',
    ];
    $requestedWith = [null, 'XMLHttpRequest', 'xmlhttprequest', 'fetch'];
    $pjax = [null, 'true', ''];

    $cases = [];
    foreach ($accepts as $accept) {
        foreach ($requestedWith as $with) {
            foreach ($pjax as $p) {
                $headers = [];
                if ($accept !== null) {
                    $headers['Accept'] = $accept;
                }
                if ($with !== null) {
                    $headers['X-Requested-With'] = $with;
                }
                if ($p !== null) {
                    $headers['X-PJAX'] = $p;
                }
                $server = [];
                foreach ($headers as $name => $value) {
                    $server['HTTP_'.strtoupper(str_replace('-', '_', $name))] = $value;
                }
                $request = Request::create('http://localhost/login', 'GET', [], [], [], $server);
                // Request::create sets a default Accept; a case without one must have none.
                if ($accept === null) {
                    $request->headers->remove('Accept');
                }
                $cases[] = [
                    'headers' => (object) $headers,
                    'expects_json' => $request->expectsJson(),
                    'wants_json' => $request->wantsJson(),
                ];
            }
        }
    }

    return ['cases' => $cases];
});
