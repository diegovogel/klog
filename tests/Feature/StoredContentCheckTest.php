<?php

use App\Models\Memory;
use App\Models\User;
use App\Models\WebClipping;
use App\Services\HostValidator;
use App\Services\HtmlSanitizer;
use App\Services\WebClippingContentService;
use Dom\HTMLDocument;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Log;

/**
 * Random strings built from fragments that exercise the sanitizer, the
 * extractor and the check: tag shapes, attribute quoting, entities, NUL,
 * whitespace and invalid UTF-8. Seeded, so a failure reproduces.
 *
 * @return array<int, string>
 */
function storedContentFuzzInputs(int $seed, int $count): array
{
    $fragments = [
        '<', '>', '/', '</', '/>', '"', "'", '=', ' ', "\t", "\n", "\x0B", "\f", "\r", "\0", '&', '&amp;', '&lt;',
        '&gt;', '&quot;', '&#039;', '&#60;', '&#x3c;', '&lt;script&gt;', 'a', 'p', 'br', 'em', 'strong', 'h1',
        'li', 'ul', 'blockquote', 'script', 'img', 'svg', 'body', 'title', 'href', 'target', 'rel', 'onerror',
        'onclick', 'class', 'https://e.com/', 'http://e.com', 'javascript:alert(1)', 'data:x', 'x', 'é', "\xff",
        "\xc3", "\xed\xa0\x80", '<!--', '-->', '<?', '?>', '<!doctype', 'STRONG', 'A', 'P', '<a href="',
        '<a href="https://e.com/" target="_blank" rel="noopener">', '</a>', '<p>', '</p>', '<br/>', '<script>',
        '</script>', '<style>', '</style>', '<body>', '</body>',
    ];

    mt_srand($seed);
    $inputs = [];

    for ($n = 0; $n < $count; $n++) {
        $input = '';

        for ($length = mt_rand(1, 24); $length > 0; $length--) {
            $input .= $fragments[mt_rand(0, count($fragments) - 1)];
        }

        $inputs[] = $input;
    }

    mt_srand();

    return $inputs;
}

/**
 * Whether a browser's HTML5 parser, given the content inside the card's div,
 * still finds the markup the page puts after it.
 */
function storedContentKeepsFollowingMarkup(string $content): bool
{
    $page = '<!DOCTYPE html><body><div>'.$content.'</div><p id="after-content"></p></body>';

    return HTMLDocument::createFromString($page, LIBXML_NOERROR)->getElementById('after-content') !== null;
}

beforeEach(function () {
    $this->sanitizer = new HtmlSanitizer;
});

describe('stored-content check for memories', function () {
    it('accepts the shapes the memory writers produce', function (string $content) {
        expect($this->sanitizer->passesStoredMemoryCheck($content))->toBeTrue();
    })->with([
        'empty' => '',
        'plain text' => 'plain text & more',
        'a lone less-than' => "a < b, 1 <\t2, ends with <",
        'allowed tags' => '<strong>b</strong><em>i</em><br>',
        'self-closed allowed tags in any case' => '<STRONG/><Em/><a/><bR/>',
        'a bare link' => '<a>x</a>',
        'an empty href' => '<a href="">x</a>',
        'a link with escaped values' => '<a href="https://e.com/?a=1&amp;b=&quot;2&quot;&#039;&lt;&gt;" target="_blank" rel="noopener noreferrer">x</a>',
        'an href with leading space and upper case' => '<a href="  HTTP://e.com">x</a>',
        'end tags with junk' => "</STRONG></em/></a junk here></br\t x=\"y\">",
        'an end tag whose quoted junk holds a greater-than' => '</em a=">">x',
        'an end tag with a vertical tab in its name' => "</em\x0Bb\">\">x",
        'demo seeder paragraphs' => '<p>We drove up to the lake &amp; stayed late.</p><p>Second paragraph.</p>',
    ]);

    it('rejects anything else', function (string $content) {
        expect($this->sanitizer->passesStoredMemoryCheck($content))->toBeFalse();
    })->with([
        'a script tag' => '<script>alert(1)</script>',
        'an onerror attribute' => '<img src=x onerror=alert(1)>',
        'a javascript href' => '<a href="javascript:alert(1)">x</a>',
        'an extra attribute' => '<a href="https://e.com" onclick="x">x</a>',
        'single quotes' => "<a href='https://e.com'>x</a>",
        'junk after a value' => '<a href="https://e.com"x>',
        'two spaces' => '<a  href="https://e.com">x</a>',
        'a less-than in a value' => '<a href="https://e.com/"><">x</a>',
        'a bare ampersand in a value' => '<a href="https://e.com/&">x</a>',
        'unknown attribute after repeats' => '<a target="_blank" target="_blank" rel="a" rel="b" href="https://e.com" href="https://f.com" x="">',
        'a space before the bracket' => '<strong >x</strong>',
        'a capitalised start tag' => '<Strong>x</strong>',
        'a paragraph with a class' => '<p class="x">y</p>',
        'an upper-case paragraph' => '<P>y</p>',
        'a heading' => '<h1>x</h1>',
        'a comment' => '<!-- x -->',
        'a doctype' => '<!doctype html>',
        'a processing instruction' => '<?php echo 1 ?>',
        'an end tag not allowed' => '</div>',
        'a NUL in an end tag' => "</strong\x00>",
        'an end tag whose double quote is still open at the end' => '</em a"=">x',
        'an end tag whose single quote is still open at the end' => "</strong a'='>x",
        'an end tag whose quote opens after spaces round the equals sign' => '</a x = "> y',
        'an unclosed end tag' => '</strong',
        'an unclosed start tag' => '<strong',
        'a NUL in text' => "a\x00b",
        'a space after a self-closing slash' => '<br/ >',
        'an svg onload' => '<svg/onload=alert(1)>',
        'invalid UTF-8 in a value' => "<a href=\"https://e.com\" rel=\"\xff\">x</a>",
        'a surrogate in a value' => "<a href=\"https://e.com\" rel=\"\xed\xa0\x80\">x</a>",
    ]);

    it('accepts everything the sanitizer writes', function () {
        $inputs = [
            '<A HREF="https://e.com" TARGET="_top" onclick="x">y</A>',
            '<strong class="a">b</strong><em/>',
            '<a href="http://e.com/<x>">z</a>',
            "<a href=\"https://e.com\"\n rel=\"x\">y</a>",
            str_repeat('<a href="https://e.com/é">', 3),
            '<script>alert(1)</script><img src=x onerror=alert(1)>',
            '<a href="javascript:alert(1)" target="_blank">x</a>',
            '<a href="https://e.com/?q=&quot;<>\'">x</a>',
            "<a href='https://e.com' rel=\"a'b\">x</a>",
            '<p>para</p><h1>head</h1><div onclick="x">d</div>',
            "<strong\x00>x</strong>",
            "text with \xff invalid bytes <em>and</em> tags",
            '<!-- c --><?php x ?><!doctype html>',
            '1 < 2 and 3 <4 and <',
            '</strong junk="x"><br/ >',
            '</em a"=">x',
            "</strong a'='>x<em>y</em>",
            ...storedContentFuzzInputs(26, 3000),
        ];

        $checked = 0;

        foreach ($inputs as $input) {
            $output = $this->sanitizer->sanitize($input);

            if ($output === null) {
                continue;
            }

            $checked++;
            expect($this->sanitizer->passesStoredMemoryCheck($output))
                ->toBeTrue('sanitize('.json_encode($input, JSON_INVALID_UTF8_SUBSTITUTE).') fails the check')
                ->and(storedContentKeepsFollowingMarkup($output))
                ->toBeTrue('sanitize('.json_encode($input, JSON_INVALID_UTF8_SUBSTITUTE).') swallows the markup after it');
        }

        expect($checked)->toBeGreaterThan(2000);
    });
});

describe('stored-content check for web clippings', function () {
    it('accepts the shapes the extractor produces', function (string $content) {
        expect($this->sanitizer->passesStoredClippingCheck($content))->toBeTrue();
    })->with([
        'structural tags' => '<h1>t</h1><p>a</p><UL><li>x</li></UL><br/><blockquote>q</blockquote>',
        'a self-closed heading' => '<H6/>',
        'an end tag with junk' => '</p junk>',
        'an end tag whose quoted junk holds a greater-than' => '<p>a</p a=">">b',
        'text with entities left decoded' => '<p>a < b & c</p>',
    ]);

    it('rejects anything else', function (string $content) {
        expect($this->sanitizer->passesStoredClippingCheck($content))->toBeFalse();
    })->with([
        'an attribute' => '<p class="x">',
        'a link' => '<a>x</a>',
        'a memory-only tag' => '<strong>x</strong>',
        'a script tag' => '<script>',
        'a space before the bracket' => '<p >',
        'an onerror attribute' => '<img src=x onerror=alert(1)>',
        'a NUL in a tag' => "<p\x00>",
        'an end tag whose quote is still open at the end' => '<p>Intro</p></p a"=">more',
    ]);

    it('accepts everything the extractor writes', function () {
        $this->mock(HostValidator::class)
            ->shouldReceive('resolvePublic')
            ->andReturn(['93.184.215.14']);

        $page = '';
        Http::fake(function () use (&$page) {
            return Http::response($page);
        });

        $pages = [
            '<html><head><title>T</title></head><body><h1>Head</h1><p class="a" onclick="x">Para</p><ul><li>One</li></ul></body></html>',
            '<body><p>&lt;script&gt;alert(1)&lt;/script&gt; &lt;p onclick="x"&gt;encoded&lt;/p&gt;</p></body>',
            '<body><blockquote cite="x">q</blockquote><br/><BR CLEAR="all"><img src=x onerror=alert(1)><a href="javascript:x">l</a></body>',
            '<body><p>1 &lt; 2 and 3 &lt;4 and &amp;lt;b&amp;gt;</p><svg><script>x</script></svg></body>',
            "<body><p>NUL\x00 and \xff bytes</p></p junk='x'></body>",
            '<body><p>Intro</p></p a"=">more</body>',
            '<body><p>Intro</p>&lt;/p a"="&gt;more</body>',
            ...array_map(fn (string $body): string => '<body>'.$body.'</body>', storedContentFuzzInputs(2626, 600)),
        ];

        $service = app(WebClippingContentService::class);
        $checked = 0;

        foreach ($pages as $candidate) {
            $page = $candidate;
            $content = $service->extractText('https://example.com/')['content'];

            if ($content === null) {
                continue;
            }

            $checked++;
            expect($this->sanitizer->passesStoredClippingCheck($content))
                ->toBeTrue('the extractor output for '.json_encode($candidate, JSON_INVALID_UTF8_SUBSTITUTE).' fails the check')
                ->and(storedContentKeepsFollowingMarkup($content))
                ->toBeTrue('the extractor output for '.json_encode($candidate, JSON_INVALID_UTF8_SUBSTITUTE).' swallows the markup after it');
        }

        expect($checked)->toBeGreaterThan(300);
    });
});

describe('stored-content check against a browser', function () {
    it('has the writers keep only the name of an end tag', function () {
        $this->mock(HostValidator::class)
            ->shouldReceive('resolvePublic')
            ->andReturn(['93.184.215.14']);
        Http::fake(['*' => Http::response('<body><p>Intro</p></p a"=">more</body>')]);

        expect($this->sanitizer->sanitize('</em a"=">x</strong junk>'))->toBe('</em>x</strong>')
            ->and(app(WebClippingContentService::class)->extractText('https://example.com/')['content'])->toBe('<p>Intro</p></p>more');
    });

    it('never accepts content that swallows the markup after it', function (string $check) {
        $inputs = [
            '</em a"=">x', "</strong a'='>x", '<p>Intro</p></p a"=">more', '</p a=">">x', "</p\x0Bb\">\">x",
            ...storedContentFuzzInputs(2026, 30000),
        ];
        $passed = 0;

        foreach ($inputs as $input) {
            if (! $this->sanitizer->{$check}($input)) {
                continue;
            }

            $passed++;
            expect(storedContentKeepsFollowingMarkup($input))
                ->toBeTrue($check.' accepts '.json_encode($input, JSON_INVALID_UTF8_SUBSTITUTE).', which swallows the markup after it');
        }

        expect($passed)->toBeGreaterThan(200);
    })->with(['passesStoredMemoryCheck', 'passesStoredClippingCheck']);
});

describe('memory card', function () {
    it('prints memory content that passes the check as HTML', function () {
        Log::spy();
        $content = '<strong>bold</strong> and <a href="https://example.com" target="_blank" rel="noopener noreferrer">a link</a>';
        Memory::factory()->create(['content' => $content]);

        $this->actingAs(User::factory()->create())
            ->get('/')
            ->assertOk()
            ->assertSee('<div class="memory-card__text">'.$content.'</div>', false);

        Log::shouldNotHaveReceived('warning');
    });

    it('prints memory content that fails the check escaped and logs the memory id', function (string $content) {
        Log::spy();
        $memory = Memory::factory()->create(['content' => $content]);

        $this->actingAs(User::factory()->create())
            ->get('/')
            ->assertOk()
            ->assertSee('<div class="memory-card__text">'.e($content).'</div>', false)
            ->assertDontSee($content, false);

        Log::shouldHaveReceived('warning')
            ->once()
            ->with('Stored content failed the stored-content check and was printed escaped', ['memory_id' => $memory->id]);
    })->with([
        'a script tag' => '<p>Hi</p><script>alert(1)</script>',
        'an onerror attribute' => '<img src=x onerror=alert(1)>',
        'a javascript href' => '<a href="javascript:alert(1)">click</a>',
        'a tag not allowed' => '<iframe src="https://example.com"></iframe>',
        'unclosed markup' => 'text <strong',
    ]);

    it('applies the check to the cards on the search page too', function () {
        Log::spy();
        $trusted = '<strong>kept</strong> as HTML';
        $untrusted = '<img src=x onerror=alert(1)>';
        $trustedMemory = Memory::factory()->create(['content' => $trusted]);
        $untrustedMemory = Memory::factory()->create(['content' => $untrusted]);

        $this->actingAs(User::factory()->create())
            ->get(route('search'))
            ->assertOk()
            ->assertSee('<div class="memory-card__text">'.$trusted.'</div>', false)
            ->assertSee('<div class="memory-card__text">'.e($untrusted).'</div>', false)
            ->assertDontSee($untrusted, false);

        Log::shouldHaveReceived('warning')
            ->once()
            ->with('Stored content failed the stored-content check and was printed escaped', ['memory_id' => $untrustedMemory->id]);
        Log::shouldNotHaveReceived('warning', [Mockery::any(), ['memory_id' => $trustedMemory->id]]);
    });

    it('prints clipping content that passes the check as HTML', function () {
        Log::spy();
        $content = '<h2>Title</h2><p>Body</p><ul><li>One</li></ul>';
        $memory = Memory::factory()->create(['content' => null]);
        WebClipping::factory()->for($memory)->create(['content' => $content]);

        $this->actingAs(User::factory()->create())
            ->get('/')
            ->assertOk()
            ->assertSee('<div class="clipping-content-dialog__body">'.$content.'</div>', false);

        Log::shouldNotHaveReceived('warning');
    });

    it('prints clipping content that fails the check escaped and logs the clipping id', function (string $content) {
        Log::spy();
        $memory = Memory::factory()->create(['content' => null]);
        $clipping = WebClipping::factory()->for($memory)->create(['content' => $content]);

        $this->actingAs(User::factory()->create())
            ->get('/')
            ->assertOk()
            ->assertSee('<div class="clipping-content-dialog__body">'.e($content).'</div>', false)
            ->assertDontSee($content, false);

        Log::shouldHaveReceived('warning')
            ->once()
            ->with('Stored content failed the stored-content check and was printed escaped', ['web_clipping_id' => $clipping->id]);
    })->with([
        'a script tag' => '<p>Hi</p><script>alert(1)</script>',
        'an onerror attribute' => '<p onclick="x">Hi</p><img src=x onerror=alert(1)>',
        'a javascript href' => '<a href="javascript:alert(1)">click</a>',
        'a tag not allowed' => '<p>Hi</p><strong>there</strong>',
        'unclosed markup' => '<p>text</p><h2',
    ]);
});
