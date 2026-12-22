<?php

// php_url.json: which clipping URLs PHP lets the screenshot browser open.
// "valid" is filter_var's answer for the string as it stands, for
// go/internal/netguard. "opens" is the URL ScreenshotService gives the
// browser for it (percent-encoding, trim and the library's refusals), or
// null with the refusal in "error", for go/internal/clippings. Nothing is
// started.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Services\ScreenshotService;
use Spatie\Browsershot\Exceptions\FileUrlNotAllowed;

return golden_script(function (): array {
    $label = str_repeat('a', 63);
    $name253 = str_repeat($label.'.', 3).str_repeat('a', 61);

    $urls = [
        'https://example.com/', 'HTTP://EXAMPLE.COM/A?b=C#d', 'https://example.com/wiki/Zürich?q=ü&a[]=%C3%BC',
        'https://exämple.com/', 'https://example.com/😀', "https://example.com/\xff\xc3",
        'http://under_score.example.com/', 'http://example.com/under_score?a_b=c_d', 'http://-a.example.com/',
        'http://a-.example.com/', 'http://a.-b.com/', 'http://example-.com/', 'http://example.com-/', 'http://a-/',
        'http://a-./', 'http://example.com-./', 'http://.a/', 'http://a./', 'http://a../', 'http://a..b/', 'http://./',
        "http://{$label}.com/", "http://{$label}a.com/", "http://{$name253}/", "http://{$name253}a/", "http://{$name253}./",
        'http://exa mple.com/', 'http://example.com/a b', 'http://%41example.com/', 'http://example.com/%41%zz%',
        'http://example.com:99999/', 'http://example.com:65535/', 'http://example.com:65536/', 'http://example.com:abc/',
        'http://example.com:/', 'http://example.com:-1/', 'http://example.com:0/', 'http://example.com:80:90/',
        'http://example.com/{a}', 'http://example.com/"x"', 'http://example.com/<a>|^`\\~', "http://example.com/a'b",
        'http://user@example.com/', 'http://user:pass@example.com/', 'http://us%40er:p%3a@example.com/',
        'http://us er@example.com/', 'http://a"b@example.com/', 'http://a[b@example.com/', 'http://a%zz@example.com/',
        'http://a%4@example.com/', 'http://%2a@example.com/', 'http://%a2@example.com/', 'http://%FF@example.com/',
        'http://u:%C3%BC@example.com/', 'http://u:{p}@example.com/', 'http://@example.com/', 'http://a@b@example.com/',
        'http://[::1]/', 'http://[2606:4700::1111]:8080/x', 'http://[fe80::1%25eth0]/', 'http://[1.2.3.4]/',
        'http://[::ffff:1.2.3.4]/', 'http://[::ffff:01.2.3.4]/', 'http://[v1.x]/', 'http://[::1', 'http://[]/', 'http://[/',
        'http://u"@[::1]/', 'http://[::12345]/', 'http://[1:2:3:4:5:6:7:8]/', 'http://[1:2:3:4:5:6:7:8:9]/',
        'http://1.2.3.4/', 'http://256.1.1.1/', 'http://2130706433/', 'http://0x7f000001/', 'http://127.1/',
        'http://xn--bcher-kva.example/', 'http://a/', 'http://1/', 'http:///path', 'http://', 'http:/x', 'http:x',
        'https:example.com', '//example.com/', 'example.com', 'www.example.com/x', '/path', 'http', '', ':', '?', '#',
        'file:///etc/passwd', 'file://localhost/x', 'FILE:/x', 'file:x', 'view-source:http://example.com/',
        'mailto:a@example.com', 'MAILTO:a@example.com', 'news:x', 'ftp://example.com/', 'ftp:x', 'ws://example.com/',
        'javascript:alert(1)', 'javascript://example.com/%0Aalert(1)', 'data:text/html,x', 'about:blank', 'foo://bar_baz/',
        ' http://example.com/ ', "http://example.com/\n", "\thttp://example.com/\r\n", "\x0bhttp://example.com/\x00",
        "http://example.com/\x00x", "http://exa\tmple.com/", "http://example.com/\x7f", "\u{00A0}http://example.com/",
        'http://example.com?q', 'http://example.com#f', 'http://example.com//a//b', 'http://example.com\\@evil.example/',
    ];

    // Seeded strings built from the pieces that decide the answer.
    $tokens = [
        'a', 'b', 'x', '1', '0', 'ex', 'com', '.', '.', '.', '-', '-', '_', ':', ':', '/', '/', '//', '@', '?', '#', '%',
        '%41', '%2', '[', ']', '::', '80', '65536', ' ', "\t", '"', "'", '{', '|', '\\', '^', '`', '<', '!', '$', '&', '(',
        '*', '+', ',', ';', '=', '~', 'é', "\xff", "\x00", $label,
    ];
    $heads = ['http://', 'http://', 'http://', 'https://', 'HtTp://', 'http://u@', 'http://[', 'ftp://', 'file://', 'mailto:', 'news:', 'x://', 'x:', ''];
    mt_srand(8);
    $seen = array_flip($urls);
    for ($i = 0; $i < 4000; $i++) {
        $s = $heads[mt_rand(0, count($heads) - 1)];
        for ($n = mt_rand(0, 8); $n > 0; $n--) {
            $s .= $tokens[mt_rand(0, count($tokens) - 1)];
        }
        if (! isset($seen[$s])) {
            $seen[$s] = true;
            $urls[] = $s;
        }
    }

    $cases = [];
    $service = app(ScreenshotService::class);
    foreach ($urls as $url) {
        $url = (string) $url;
        $case = ['url' => golden_str($url), 'valid' => filter_var($url, FILTER_VALIDATE_URL) !== false];
        try {
            $case['opens'] = golden_str($service->browsershot($url, '127.0.0.1:1')->createScreenshotCommand()['url']);
        } catch (FileUrlNotAllowed $e) {
            $case['opens'] = null;
            $case['error'] = golden_str($e->getMessage());
        }
        $cases[] = $case;
    }

    return ['cases' => $cases];
});
