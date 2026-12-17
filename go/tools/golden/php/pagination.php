<?php

// pagination.json: the feed's paginator (GET /, 10 per page), for
// go/internal/web's paginator and go/internal/store's FeedPage.
//
// For each total of live memories and each `page` input, GET /?page=... runs
// through the HTTP kernel as a signed-in user (the app's middleware trims
// the input first; a list sends page[]=2). A case records the status, the
// ids of the memories on the page, the paginator's current page and
// hasPages(), and the HTML of links() (the tailwind view under
// resources/views/vendor/pagination), which the page prints inside
// feed__pagination when there are memories. Where the request fails, the
// exception class and message take their place: from 922337203685477582 to
// PHP_INT_MAX, (page - 1) * 10 is past PHP_INT_MAX and offset()'s int cast
// warns (D66); with no memories paginate() never computes the offset.
//
// Memory n (1-based) is dated 2020-01-01 plus n days, so the feed lists
// them newest first with no ties.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Models\Memory;
use App\Models\User;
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
    $user = User::factory()->create(['name' => 'Golden']);

    $totals = [0, 1, 10, 11, 25, 130, 141];
    $pages = ['1', '2', ' 2', '+2', '02', '2.0', 'abc', '0', '-1', ['2'], '14', '99', '922337203685477581',
        '922337203685477582', '9223372036854775807', '9223372036854775808'];

    $send = function (string|array $page) use ($kernel, $user): array {
        Auth::guard('web')->setUser($user);
        $request = Request::create('http://localhost/', 'GET', ['page' => $page]);
        $response = $kernel->handle($request);
        $kernel->terminate($request, $response);
        Auth::guard('web')->forgetUser();

        $case = ['status' => $response->getStatusCode()];
        if ($response->exception !== null) {
            return $case + ['exception' => get_class($response->exception), 'message' => $response->exception->getMessage()];
        }
        if ($response->getStatusCode() !== 200) {
            throw new RuntimeException('GET /?page='.json_encode($page).' answered '.$response->getStatusCode());
        }
        $paginator = $response->original->getData()['memories'];
        $links = (string) $paginator->links();
        $body = $response->getContent();
        if ($paginator->isNotEmpty() && ! str_contains($body, '<div class="feed__pagination">')) {
            throw new RuntimeException('the feed did not print its pagination block');
        }

        return $case + [
            'ids' => $paginator->getCollection()->pluck('id')->all(),
            'current_page' => $paginator->currentPage(),
            'has_pages' => $paginator->hasPages(),
            'links' => $links,
            'empty_state' => str_contains($body, '<h2 class="feed__empty-title">No memories yet</h2>'),
        ];
    };

    $cases = [];
    $made = 0;
    foreach ($totals as $total) {
        for (; $made < $total; $made++) {
            $n = $made + 1;
            Memory::factory()->create(['user_id' => $user->id, 'title' => "Memory {$n}", 'content' => null,
                'memory_date' => Carbon::parse('2020-01-01')->addDays($n)->toDateString()]);
        }
        if (Memory::count() !== $total || (int) Memory::max('id') !== $total) {
            throw new RuntimeException("expected memories 1 to {$total}");
        }
        foreach ($pages as $page) {
            $cases[] = ['total' => $total, 'page' => $page] + $send($page);
        }
    }

    return ['per_page' => 10, 'cases' => $cases];
});
