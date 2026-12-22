<?php

use App\Services\HostValidator;
use App\Services\WebClippingContentService;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Process;

beforeEach(function () {
    $this->mock(HostValidator::class)
        ->shouldReceive('resolvePublic')
        ->andReturnUsing(fn (string $host): ?array => in_array($host, ['127.0.0.1', '169.254.169.254', 'internal.example'], true)
            ? null
            : ['93.184.215.14']);
    $this->service = app(WebClippingContentService::class);
});

describe('WebClippingContentService', function () {
    describe('extractText', function () {
        it('extracts title and content from a simple page', function () {
            Http::fake([
                '*' => Http::response('<html><head><title>Test Page</title></head><body><p>Hello world</p></body></html>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['title'])->toBe('Test Page')
                ->and($result['content'])->toBe('<p>Hello world</p>');
        });

        it('fetches nothing from a private address', function (string $url) {
            Http::fake();

            expect($this->service->extractText($url))->toBe(['title' => null, 'content' => null]);

            Http::assertNothingSent();
        })->with([
            'loopback' => 'http://127.0.0.1:8080/admin',
            'cloud metadata' => 'http://169.254.169.254/latest/meta-data/',
            'a name that resolves to a private address' => 'https://internal.example/',
        ]);

        it('stops at a redirect to a private address', function () {
            Http::fake([
                'https://example.com/*' => Http::response('', 302, ['Location' => 'http://169.254.169.254/latest/meta-data/']),
                '*' => Http::response('<html><body><p>secret</p></body></html>'),
            ]);

            expect($this->service->extractText('https://example.com/go'))->toBe(['title' => null, 'content' => null]);

            Http::assertSentCount(1);
        });

        it('follows a redirect to another public page', function () {
            Http::fake([
                'https://example.com/old' => Http::response('', 301, ['Location' => '/new']),
                'https://example.com/new' => Http::response('<html><head><title>Moved</title></head><body><p>Here now</p></body></html>'),
            ]);

            expect($this->service->extractText('https://example.com/old'))
                ->toBe(['title' => 'Moved', 'content' => '<p>Here now</p>']);

            Http::assertSent(fn (Request $request): bool => $request->url() === 'https://example.com/new');
        });

        it('returns null for failed HTTP requests', function () {
            Http::fake([
                '*' => Http::response('Not Found', 404),
            ]);

            $result = $this->service->extractText('https://example.com/missing');

            expect($result['title'])->toBeNull()
                ->and($result['content'])->toBeNull();
        });

        it('returns null content for empty pages', function () {
            Http::fake([
                '*' => Http::response('<html><head><title>Empty</title></head><body></body></html>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['title'])->toBe('Empty')
                ->and($result['content'])->toBeNull();
        });

        it('returns null title when no title tag exists', function () {
            Http::fake([
                '*' => Http::response('<html><body><p>Content</p></body></html>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['title'])->toBeNull()
                ->and($result['content'])->toBe('<p>Content</p>');
        });

        it('decodes HTML entities in title', function () {
            Http::fake([
                '*' => Http::response('<html><head><title>Tom &amp; Jerry &mdash; Classic</title></head><body><p>Content</p></body></html>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['title'])->toBe('Tom & Jerry — Classic');
        });
    });

    describe('content extraction', function () {
        it('strips script and style elements with their contents', function () {
            Http::fake([
                '*' => Http::response('<body><script>alert(1)</script><style>.x{color:red}</style><p>Content</p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Content</p>');
        });

        it('strips nav, header, footer, and aside elements', function () {
            Http::fake([
                '*' => Http::response('<body><nav>Menu</nav><header>Top</header><p>Article</p><footer>Bottom</footer><aside>Sidebar</aside></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Article</p>')
                ->and($result['content'])->not->toContain('Menu')
                ->and($result['content'])->not->toContain('Top')
                ->and($result['content'])->not->toContain('Bottom')
                ->and($result['content'])->not->toContain('Sidebar');
        });

        it('strips form, button, and menu elements', function () {
            Http::fake([
                '*' => Http::response('<body><p>Content</p><form><input></form><button>Click</button><menu>Nav</menu></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Content</p>');
        });

        it('preserves heading tags', function () {
            Http::fake([
                '*' => Http::response('<body><h1>Title</h1><h2>Subtitle</h2><p>Text</p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toContain('<h1>Title</h1>')
                ->and($result['content'])->toContain('<h2>Subtitle</h2>')
                ->and($result['content'])->toContain('<p>Text</p>');
        });

        it('preserves list tags', function () {
            Http::fake([
                '*' => Http::response('<body><ul><li>One</li><li>Two</li></ul><ol><li>First</li></ol></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toContain('<ul>')
                ->and($result['content'])->toContain('<li>One</li>')
                ->and($result['content'])->toContain('<ol>');
        });

        it('preserves blockquote tags', function () {
            Http::fake([
                '*' => Http::response('<body><blockquote>A wise quote</blockquote></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toContain('<blockquote>A wise quote</blockquote>');
        });

        it('strips attributes from preserved tags', function () {
            Http::fake([
                '*' => Http::response('<body><p class="intro" id="main" style="color:red">Text</p><h1 data-id="5">Title</h1></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toContain('<p>Text</p>')
                ->and($result['content'])->toContain('<h1>Title</h1>')
                ->and($result['content'])->not->toContain('class')
                ->and($result['content'])->not->toContain('style')
                ->and($result['content'])->not->toContain('data-id');
        });

        it('strips non-structural tags but keeps their text', function () {
            Http::fake([
                '*' => Http::response('<body><p><strong>Bold</strong> and <span class="x">span text</span></p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toContain('Bold')
                ->and($result['content'])->toContain('span text')
                ->and($result['content'])->not->toContain('<strong>')
                ->and($result['content'])->not->toContain('<span');
        });

        it('decodes HTML entities in content', function () {
            Http::fake([
                '*' => Http::response('<body><p>Tom &amp; Jerry &mdash; classic</p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toContain('Tom & Jerry — classic');
        });

        it('collapses excessive whitespace', function () {
            Http::fake([
                '*' => Http::response('<body><p>Hello     world</p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Hello world</p>');
        });

        it('removes empty tags', function () {
            Http::fake([
                '*' => Http::response('<body><p></p><p>Real content</p><div></div></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Real content</p>');
        });

        it('extracts a page past PCRE\'s default backtrack limit, and puts the limit back', function (string $html) {
            ini_set('pcre.backtrack_limit', '1000000');
            Http::fake(['*' => Http::response($html)]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>before</p><p>after</p>')
                ->and($result['title'])->not->toBeNull()
                ->and(ini_get('pcre.backtrack_limit'))->toBe('1000000');

            ini_restore('pcre.backtrack_limit');
        })->with([
            'a long script' => fn () => '<title>t</title><body><p>before</p><script>'.str_repeat('a', 1_100_000).'</script><p>after</p></body>',
            'a long title' => fn () => '<title>'.str_repeat('a', 1_100_000).'</title><body><p>before</p><p>after</p></body>',
        ]);

        it('reads a hostile page in linear time', function (string $jit) {
            // A pattern compiled with or without PCRE's JIT stays so for the
            // whole process, so each case needs a process of its own.
            $script = <<<'PHP'
                require 'vendor/autoload.php';
                $class = new ReflectionClass(App\Services\WebClippingContentService::class);
                $service = $class->newInstanceWithoutConstructor();
                $limit = App\Services\PublicHttpClient::MAX_BODY_BYTES;
                foreach (['<script>a', '<nav>a', '<title>a', '<body>a', '<body ', '<script ', '<nav '] as $open) {
                    $html = str_pad('<p>before</p>', $limit, $open);
                    $class->getMethod('extractTitle')->invoke($service, $html);
                    $class->getMethod('extractContent')->invoke($service, $html);
                }
                echo $class->getMethod('extractContent')->invoke(
                    $service,
                    str_pad('<body><p>before</p><script', $limit),
                );
                PHP;

            // Quadratic time is 40 seconds or more for any one of these.
            $result = Process::path(base_path())->timeout(30)
                ->run([PHP_BINARY, '-d', 'pcre.jit='.$jit, '-d', 'pcre.backtrack_limit=1000000000', '-r', $script]);

            expect($result->output())->toBe('<p>before</p>');
        })->with(['with JIT' => '1', 'without JIT' => '0']);

        it('puts the backtrack limit back when extraction throws', function () {
            ini_set('pcre.backtrack_limit', '1000000');
            $run = new ReflectionMethod($this->service, 'withRaisedBacktrackLimit');

            expect(fn () => $run->invoke($this->service, fn () => throw new RuntimeException('boom')))
                ->toThrow(RuntimeException::class, 'boom')
                ->and(ini_get('pcre.backtrack_limit'))->toBe('1000000');

            ini_restore('pcre.backtrack_limit');
        });

        it('processes documents without a body tag', function () {
            Http::fake([
                '*' => Http::response('<p>Loose content</p>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Loose content</p>');
        });

        it('strips iframe and svg elements', function () {
            Http::fake([
                '*' => Http::response('<body><p>Content</p><iframe src="x"></iframe><svg><circle/></svg></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Content</p>');
        });

        it('strips noscript elements', function () {
            Http::fake([
                '*' => Http::response('<body><noscript>Enable JS</noscript><p>Content</p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe('<p>Content</p>');
        });

        it('strips encoded script tags after entity decoding', function () {
            Http::fake([
                '*' => Http::response('<body><p>&lt;script&gt;alert(1)&lt;/script&gt;</p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->not->toContain('<script>')
                ->and($result['content'])->toContain('alert(1)');
        });

        it('strips encoded img tags with event handlers after entity decoding', function () {
            Http::fake([
                '*' => Http::response('<body><p>Safe text &lt;img src=x onerror=alert(1)&gt;</p></body>'),
            ]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->not->toContain('<img')
                ->and($result['content'])->not->toContain('onerror');
        });

        it('strips attributes from encoded allowed tags after entity decoding', function (string $body, string $expected) {
            Http::fake(['*' => Http::response("<body>{$body}</body>")]);

            $result = $this->service->extractText('https://example.com');

            expect($result['content'])->toBe($expected);
        })->with([
            'named entities' => ['&lt;p onclick=alert(1)&gt;Text&lt;/p&gt;', '<p>Text</p>'],
            'numeric entities' => ['&#60;h1 onfocus=alert(1) autofocus tabindex=0&#62;Text&#x3c;/h1&#x3e;', '<h1>Text</h1>'],
            'uppercase tag' => ['&lt;P ONCLICK=alert(1)&gt;Text&lt;/P&gt;', '<P>Text</P>'],
            'newline before the attribute' => ["&lt;p\nonclick=alert(1)&gt;Text&lt;/p&gt;", '<p>Text</p>'],
            'quoted closing bracket' => ['&lt;p title="&gt;" onclick=alert(1)&gt;Text&lt;/p&gt;', '<p>Text</p>'],
            'slash before the attribute' => ['&lt;p/onclick=alert(1)&gt;Text&lt;/p&gt;', 'Text</p>'],
        ]);
    });

    describe('output contract', function () {
        it('only ever outputs allowed tags with no attributes', function (string $body) {
            Http::fake(['*' => Http::response("<body>{$body}</body>")]);

            $content = (string) $this->service->extractText('https://example.com')['content'];

            // Any "<" that starts a tag must be a bare allowed tag. A "<" before a
            // space or digit is text, which strip_tags leaves alone on purpose.
            expect(preg_match('~^(?:[^<]|<(?![a-z/!?])|</?(?:h[1-6]|p|ul|ol|li|br|blockquote)\s*/?>)*$~i', $content))
                ->toBe(1, "unsafe output: {$content}");
        })->with([
            'event handler on an allowed tag' => ['<p onclick="alert(1)">Text</p>'],
            'encoded event handler' => ['&lt;p onclick=alert(1)&gt;Text&lt;/p&gt;'],
            'double-encoded tag' => ['&amp;lt;p onclick=alert(1)&amp;gt;Text'],
            'numeric entities' => ['&#60;h2 onmouseover=alert(1)&#62;Text&#60;/h2&#62;'],
            'hex entities' => ['&#x3c;li style=x&#x3e;Text'],
            'encoded script' => ['&lt;script&gt;alert(1)&lt;/script&gt;'],
            'encoded image' => ['&lt;img src=x onerror=alert(1)&gt;'],
            'encoded svg' => ['&lt;svg onload=alert(1)&gt;'],
            'encoded iframe' => ['&lt;iframe src=javascript:alert(1)&gt;&lt;/iframe&gt;'],
            'encoded link' => ['&lt;a href="javascript:alert(1)"&gt;x&lt;/a&gt;'],
            'quoted closing bracket' => ['<p title=">" onclick=alert(1)>Text</p>'],
            'slash separator' => ['<p/onclick=alert(1)>Text</p>'],
            'tab separator' => ["<p\tonclick=alert(1)>Text</p>"],
            'unclosed tag' => ['<p onclick=alert(1) Text'],
            'nested brackets' => ['<<p>p onclick=alert(1)>Text'],
            'mixed case' => ['<BlockQuote OnClick=alert(1)>Text</BlockQuote>'],
            'comment' => ['<!-- <p onclick=alert(1)> -->Text'],
            'text with comparisons' => ['<p>5 < 6 and 7 > 2</p>'],
        ]);
    });
});
