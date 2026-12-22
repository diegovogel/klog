<?php

// search_page.json: GET /search's page, for go/internal/web's template, its
// view model and the paginator's links after withQueryString().
//
// Each case is one query string through the HTTP kernel as a signed-in user,
// against an empty database and then against the fixture below, which the Go
// test builds again with the same ids. A case records the status and, for a
// 200, the ids of the results and the HTML of <section class="search"> with
// the cards cut out of search__results (the feed's tests cover the card).

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Models\Child;
use App\Models\Media;
use App\Models\Memory;
use App\Models\User;
use App\Models\WebClipping;
use Illuminate\Contracts\Http\Kernel;
use Illuminate\Http\Request;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Auth;

return golden_script(function (): array {
    if (Artisan::call('migrate', ['--force' => true]) !== 0) {
        throw new RuntimeException('migrate failed: '.Artisan::output());
    }
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));
    $kernel = app(Kernel::class);
    $viewer = User::factory()->create(['name' => 'Golden']);

    $send = function (string $query) use ($kernel, $viewer): array {
        Auth::guard('web')->setUser($viewer);
        $request = Request::create('http://localhost/search'.($query === '' ? '' : '?'.$query), 'GET');
        $response = $kernel->handle($request);
        $kernel->terminate($request, $response);
        Auth::guard('web')->forgetUser();

        $case = ['query' => $query, 'status' => $response->getStatusCode()];
        if ($response->getStatusCode() !== 200) {
            if ($response->getStatusCode() !== 302) {
                throw new RuntimeException("GET /search?{$query} answered ".$response->getStatusCode());
            }

            return $case;
        }
        $body = $response->getContent();
        $start = strpos($body, '<section class="search">');
        $end = strrpos($body, '</section>');
        if ($start === false || $end === false) {
            throw new RuntimeException("GET /search?{$query}: no search section");
        }
        $section = substr($body, $start, $end - $start + strlen('</section>'));
        $from = strpos($section, '<div class="search__results">');
        if ($from !== false) {
            $from += strlen('<div class="search__results">');
            $to = strpos($section, '<div class="search__pagination">', $from);
            if ($to === false) {
                throw new RuntimeException("GET /search?{$query}: results without their pagination block");
            }
            $section = substr($section, 0, $from).'</div>'.substr($section, $to);
        }

        return $case + [
            'ids' => $response->original->getData()['results']->getCollection()->pluck('id')->all(),
            'section' => golden_str($section),
        ];
    };

    $empty = array_map($send, ['', 'q=word', 'types%5B%5D=photo', 'user_id=1']);

    User::factory()->create(['name' => 'Anna <&> "A"', 'deactivated_at' => Carbon::now()]);
    $ana = Child::factory()->create(['name' => 'Ana']);
    $ben = Child::factory()->create(['name' => 'Ben & Co']);
    Child::factory()->create(['name' => 'Cleo'])->delete();

    // Memory n is dated 2026-01-n. The odd ones and those after 5 have
    // content; 12 has another title, 11 is trashed.
    $memories = [];
    for ($n = 1; $n <= 13; $n++) {
        $memories[$n] = Memory::factory()->create([
            'user_id' => $n === 9 || $n === 10 ? 2 : 1,
            'title' => $n === 12 ? 'other' : "word {$n}",
            'content' => $n % 2 === 1 || $n > 5 ? 'some text' : null,
            'memory_date' => sprintf('2026-01-%02d', $n),
        ]);
    }
    Media::factory()->image()->for($memories[2], 'mediable')->create();
    Media::factory()->video()->for($memories[3], 'mediable')->create();
    Media::factory()->audio()->for($memories[4], 'mediable')->create();
    WebClipping::factory()->for($memories[5])->create(['url' => 'https://example.com/unicorn', 'content' => null]);
    // As the store route does: adding a clipping does not index by itself.
    $memories[5]->reindexSearch();
    $memories[6]->syncTagNames(['beach']);
    $memories[7]->children()->attach($ana);
    $memories[8]->children()->attach($ben);
    $memories[11]->delete();
    if ($memories[13]->id !== 13) {
        throw new RuntimeException('expected memories 1 to 13');
    }

    $cases = array_map($send, [
        '',
        'page=2',
        'page=9',
        'q=word',
        'q=word&page=2',
        'q=+%22word%22+',
        'q=%3Cb%3E%22%27%26',
        'q=word%2Btext',
        'q=%2B',
        'q=%C3%28',
        'q=a%00b',
        'q=xyzzy',
        'q=unicorn',
        'q=beach',
        'q=0',
        'types%5B%5D=photo&types%5B%5D=text',
        'types%5B%5D=video&types%5B%5D=video',
        'types%5B%5D=audio',
        'types%5B%5D=webclip',
        'from=2026-01-03&to=2026-01-05',
        'from=2030-01-01',
        'to=2026-01-02',
        'children%5B%5D=1&children%5B%5D=2',
        'children%5B%5D=3',
        'user_id=2',
        'user_id=1&page=2',
        'q=word&types%5B%5D=text&from=2026-01-01&to=2026-12-31&children%5B%5D=1&user_id=1',
        // What the pagination links keep of the query string.
        'types%5B%5D=text&types%5B%5D=photo&types%5B%5D=video&types%5B%5D=audio&types%5B%5D=webclip&page=2',
        'x=1&x=2&a.b=3&q=word',
        '0=zero&5=five&07=seven&-1=neg',
        'page=2&types%5B%5D=text&types%5B%5D=photo&q=',
        'page%5B%5D=2&empty=&n%5Bk%5D%5B%5D=v&n%5Bk%5D%5B%5D=&sp=+a+b+&t=%7E.-_',
        'types%5B5%5D=text&types%5B9%5D=photo&types%5B%5D=video&types%5B%5D=audio&page=1',
        'types%5B%5D=bogus',
        'from=2026-02-01&to=2026-01-01',
    ]);

    return ['empty' => $empty, 'cases' => $cases];
});
