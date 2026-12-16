<?php

// dates.json: Carbon's diffForHumans() and toDayDateTimeString() as the
// invite mail prints its expiry ("This invitation expires 1 day from now
// (Fri, Dec 18, 2026 12:01 PM)."), for go/internal/mail's DiffForHumans and
// DayDateTime.
//
// The mail reads expires_at back from the model, so the time it prints is in
// whole seconds while now() keeps its microseconds: each case is a "now"
// (frozen with Carbon::setTestNow, sub-second in most) and a time made from
// that now cut to the second and moved by a modifier, as Carbon's modify()
// reads it (calendar months and years included). The app's timezone and
// locale are the ones Laravel sets.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Support\Carbon;

return golden_script(function (): array {
    if (config('app.timezone') !== 'UTC' || app()->getLocale() !== 'en') {
        throw new RuntimeException('the timezone or locale is not the app default');
    }

    $nows = [
        '2026-12-16 12:00:00.000000',
        '2026-12-16 12:00:00.250000',
        '2026-12-16 12:00:00.999999',
        '2026-01-31 23:59:59.500000',
        '2028-02-29 00:00:00.000001',
        '2026-03-31 08:30:15.750000',
        '2026-12-31 23:59:59.900000',
    ];
    $modifiers = [
        '+0 seconds', '+1 second', '-1 second', '+2 seconds', '-2 seconds', '+30 seconds', '-30 seconds',
        '+59 seconds', '-59 seconds', '+60 seconds', '-60 seconds', '+61 seconds', '-61 seconds',
        '+119 seconds', '-119 seconds', '+120 seconds', '-120 seconds', '+59 minutes', '-59 minutes',
        '+1 hour', '-1 hour', '+1 hour -1 second', '-1 hour +1 second', '+23 hours', '-23 hours',
        '+1 day -1 second', '-1 day +1 second', '+1 day', '-1 day', '+1 day +1 second', '+2 days -1 second',
        '+2 days', '-2 days', '+2 days +1 second', '+6 days', '-6 days', '+7 days', '-7 days', '+13 days',
        '+14 days', '-14 days', '+20 days', '+21 days', '+27 days', '+28 days', '+29 days', '+30 days',
        '-30 days', '+31 days', '-31 days', '+1 month -1 second', '+1 month', '-1 month', '+1 month +1 second',
        '+2 months', '-2 months', '+11 months', '-11 months', '+1 year -1 second', '+1 year', '-1 year',
        '+1 year +1 day', '+2 years', '-2 years', '+10 years', '-10 years',
    ];

    $cases = [];
    try {
        foreach ($nows as $now) {
            $frozen = Carbon::createFromFormat('Y-m-d H:i:s.u', $now, 'UTC');
            Carbon::setTestNow($frozen);
            foreach ($modifiers as $modifier) {
                $t = Carbon::createFromFormat('Y-m-d H:i:s', $frozen->format('Y-m-d H:i:s'), 'UTC')->modify($modifier);
                $cases[] = [
                    'now' => $now,
                    'modifier' => $modifier,
                    'time' => $t->format('Y-m-d H:i:s'),
                    'diff_for_humans' => $t->diffForHumans(),
                    'day_date_time' => $t->toDayDateTimeString(),
                ];
            }
        }
    } finally {
        Carbon::setTestNow();
    }

    // toDayDateTimeString around the clock: midnight, noon and single-digit
    // days and hours.
    $clock = [];
    foreach (['2026-12-18 00:00:00', '2026-12-18 00:59:00', '2026-12-18 09:05:00', '2026-12-18 11:59:59',
        '2026-12-18 12:00:00', '2026-12-18 12:01:00', '2026-12-18 13:00:00', '2026-12-18 23:59:59',
        '2027-01-01 07:07:07', '2027-05-03 15:45:00'] as $time) {
        $clock[] = ['time' => $time, 'day_date_time' => Carbon::parse($time, 'UTC')->toDayDateTimeString()];
    }

    return ['cases' => $cases, 'clock' => $clock];
});
