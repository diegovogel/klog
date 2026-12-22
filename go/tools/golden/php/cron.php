<?php

// cron.json: what the library behind Laravel's scheduler answers for
// go/internal/cron, and the schedule routes/console.php registers, which the
// Go task table is compared with. The library's version is in the golden's
// packages, so composer.lock itself is no source.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Cron\CronExpression;
use Illuminate\Console\Scheduling\Schedule;
use Illuminate\Support\Facades\Schedule as ScheduleFacade;

return golden_script(function (): array {
    mt_srand(1);

    // "E": the library throws an Error isDue does not catch, as for "*/-1".
    $due = fn (CronExpression $e, array $times): string => implode('', array_map(
        function (string $t) use ($e): string {
            try {
                return $e->isDue($t) ? '1' : '0';
            } catch (ValueError) {
                return 'E';
            }
        },
        $times,
    ));

    // Random expressions from the grammar go/internal/cron accepts.
    $bounds = [[0, 59], [0, 23], [1, 31], [1, 12], [0, 7]];
    $value = function (int $i) use ($bounds): int {
        return mt_rand($bounds[$i][0], $bounds[$i][1]);
    };
    $item = function (int $i) use ($bounds, $value): string {
        $step = mt_rand(1, $bounds[$i][1]);
        $a = $value($i);
        $b = $value($i);
        [$a, $b] = [min($a, $b), max($a, $b)];
        if ($i === 4 && ($a === 7 || $b === 0)) {
            [$a, $b] = [1, 5];
        }

        return match (mt_rand(0, 5)) {
            0 => '*',
            1 => "*/{$step}",
            2 => "{$a}-{$b}",
            3 => "{$a}-{$b}/{$step}",
            4 => sprintf('%02d', $value($i)),
            default => (string) $value($i),
        };
    };
    $expression = function () use ($item): string {
        $fields = [];
        for ($i = 0; $i < 5; $i++) {
            if (mt_rand(0, 2) === 0) {
                $fields[] = '*';

                continue;
            }
            $items = [];
            for ($n = mt_rand(0, 4) === 0 ? mt_rand(2, 3) : 1; $n > 0; $n--) {
                $items[] = $item($i);
            }
            $fields[] = implode(',', $items);
        }

        return implode(' ', $fields);
    };

    // Times are drawn mostly from the values each field matches by itself, so
    // that many of them are due.
    $matching = function (string $pattern, array $values, string $format): array {
        $e = new CronExpression($pattern);
        $out = array_values(array_filter($values, fn (int $v): bool => $e->isDue(sprintf($format, $v))));

        return $out === [] ? $values : $out;
    };
    $pick = fn (array $matched, int $min, int $max): int => mt_rand(0, 4) === 0
        ? mt_rand($min, $max)
        : $matched[mt_rand(0, count($matched) - 1)];

    $random = [];
    for ($n = 0; $n < 400; $n++) {
        $expr = $expression();
        [$minute, $hour, $dom, $month] = explode(' ', $expr);
        $minutes = $matching("{$minute} * * * *", range(0, 59), '2027-01-01 00:%02d');
        $hours = $matching("* {$hour} * * *", range(0, 23), '2027-01-01 %02d:00');
        $months = $matching("* * * {$month} *", range(1, 12), '2027-%02d-01 00:00');
        $days = $matching("* * {$dom} * *", range(1, 31), '2027-01-%02d 00:00');
        $times = [];
        for ($i = 0; $i < 30; $i++) {
            $first = sprintf('%d-%02d-01', mt_rand(2026, 2029), $pick($months, 1, 12));
            $date = date_create_immutable($first)->modify('+'.($pick($days, 1, 31) - 1).' days');
            $times[] = sprintf('%s %02d:%02d', $date->format('Y-m-d'), $pick($hours, 0, 23), $pick($minutes, 0, 59));
        }
        $random[] = ['expr' => $expr, 'times' => $times, 'due' => $due(new CronExpression($expr), $times)];
    }

    // Forms each side accepts or refuses.
    $times = [
        '2026-12-22 00:00', '2026-12-22 00:05', '2026-12-22 02:00', '2026-12-22 01:30', '2026-12-22 00:59',
        '2026-12-22 23:00', '2026-12-27 00:00', '2027-01-01 00:00', '2027-02-01 00:00', '2027-02-02 00:00',
        '2027-03-15 00:00', '2027-04-04 00:00', '2028-02-29 00:00',
    ];
    $fixed = [];
    foreach ([
        config('klog.demo_reset_cron'), '*/5 * * * *', '* * * * *', '0 0 * * *', '0  */2 * * *', ' 0 */2 * * * ',
        "0\t*/2\t*\t*\t*", "0\n0\r*\f*\v*", '@daily', '@hourly', '@weekly', '@midnight', '@yearly', '@annually',
        '@monthly', '@DAILY', '@Weekly', ' @daily', '@daily ', '@reboot', '@every 5m',
        '0 0 * JAN *', '0 0 * jan,MAR *', '0 0 * * MON', '0 0 * * mon-fri', '0 0 * * SUN', '0 0 * * 7',
        '0 0 * * 0', '0 0 * * 1-7', '0 0 * * 0-7', '0 0 * * 5-7', '0 0 * * 5-7/2', '0 0 * * 0-5/7',
        '0 0 * * 1-5/7', '0 0 * * */7', '0 0 * * */6', '0 0 * * 7-7', '0 0 * * 0-0', '0 0 * * SUN-SAT',
        '0 0 ? * *', '0 0 * * ?', '0 0 L * *', '0 0 15W * *', '0 0 * * 5#2', '0 0 * * 5L',
        '5-1 * * * *', '59-0 * * * *', '0 0 * * 5-1', '*-5 * * * *', '1-* * * * *', '1-2-3 * * * *',
        '*/0 * * * *', '*/1 * * * *', '*/59 * * * *', '*/60 * * * *', '*/61 * * * *', '*/100 * * * *',
        '0 */23 * * *', '0 */25 * * *', '1-5/10 * * * *', '0 0 */31 * *', '0 0 1 */12 *', '5/15 * * * *',
        '5/0 * * * *', '0/5 * * * *', '*/05 * * * *', '*/+5 * * * *', '*/-1 * * * *', '*/a * * * *',
        '*/1.5 * * * *', '/5 * * * *', '5/ * * * *', '*/5/2 * * * *',
        '60 * * * *', '* 24 * * *', '* * 0 * *', '* * 32 * *', '* * * 0 *', '* * * 13 *', '* * * * 8',
        '-1 * * * *', '1.5 * * * *', '01 * * * *', '007 * * * *', '+1 * * * *', 'a * * * *',
        '0 0 1 * MON', '0 0 */2 * MON', '0 0 1-31 * MON', '0 0 */1 * 5', '0 0 15 * */1', '0 0 *,5 * MON',
        '0 0 31 2 *', '0 0 30 2 *', '0 0 29 2 *', '0 0 31 2 MON', '0 0 30,31 2 1', '0 0 31 4,6 0',
        '0 0 29 2 MON', '0 0 31 2 0',
        '0 0 * *', '* * * * * *', '0 0 * * * 2027', '', '   ', 'hourly', '0 0,, * * *', '0, * * * *',
        ',5 * * * *',
    ] as $expr) {
        try {
            $e = new CronExpression($expr);
        } catch (InvalidArgumentException) {
            $fixed[] = ['expr' => $expr, 'accepted' => false, 'due' => ''];

            continue;
        }
        $fixed[] = ['expr' => $expr, 'accepted' => true, 'due' => $due($e, $times)];
    }

    // The schedule of each mode: routes/console.php asks the mode as it loads.
    $schedule = [];
    foreach (['normal' => false, 'demo' => true] as $mode => $demo) {
        config(['klog.is_demo' => $demo]);
        $events = new Schedule;
        app()->instance(Schedule::class, $events);
        ScheduleFacade::clearResolvedInstance(Schedule::class);
        require base_path('routes/console.php');
        $schedule[$mode] = array_map(fn ($event): array => [
            'expr' => $event->expression,
            // "'/path/php' 'artisan' name" for a command; a closure has none.
            'command' => preg_match('/artisan\W+([\w:-]+)/', (string) $event->command, $m) === 1 ? $m[1] : '',
        ], $events->events());
    }

    return ['times' => $times, 'fixed' => $fixed, 'random' => $random, 'schedule' => $schedule];
});
