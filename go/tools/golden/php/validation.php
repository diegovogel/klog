<?php

// validation.json: Laravel's validation messages and the app's forms, for
// go/internal/validate's Message and Validator.
//
// "messages" holds every English line of lang/en/validation.php (as the
// translator's dotted key, "max.string") for a few field names, with each
// of its placeholders given a value, after the validator's own
// :attribute replacement (makeReplacements) and a strtr of the rest.
//
// "forms" runs each form the app validates (a form request, or a
// controller's $request->validate()) over a list of submissions, as a
// request reaches it: built with Request::create, cleaned by TrimStrings and
// ConvertEmptyStringsToNull, then handed to the form request (with its
// prepareForValidation and after hooks). Per case: "raw" is what was
// submitted, "input" the data the validator saw ($request->all() then),
// "errors" the messages per field in order ([] when it passed), and the
// form's error bag. Values are pairs as in input_shape.json; a file also has
// "type", the type Symfony sniffs from its contents.
//
// The database holds two users (ids 1 and 2; the first signed in, with the
// password "correct-horse"), children 1, 2 and the soft-deleted 3, and tags
// 1 and the soft-deleted 2. The clock is 2026-01-15 12:00:00 UTC.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Enums\TwoFactorMethod;
use App\Http\Requests\Auth\AcceptInviteRequest;
use App\Http\Requests\Auth\LoginRequest;
use App\Http\Requests\Auth\TwoFactorChallengeRequest;
use App\Http\Requests\CheckUrlRequest;
use App\Http\Requests\InitUploadRequest;
use App\Http\Requests\SearchRequest;
use App\Http\Requests\Settings\InviteUserRequest;
use App\Http\Requests\Settings\LogOutOtherDevicesRequest;
use App\Http\Requests\Settings\UpdateAccountRequest;
use App\Http\Requests\Settings\UpdateMaintainerEmailRequest;
use App\Http\Requests\Settings\UpdatePasswordRequest;
use App\Http\Requests\Settings\UpdateTwoFactorExpirationRequest;
use App\Http\Requests\Settings\UpdateUserRoleRequest;
use App\Http\Requests\StoreChunkRequest;
use App\Http\Requests\StoreMemoryRequest;
use App\Models\User;
use Illuminate\Foundation\Http\Middleware\ConvertEmptyStringsToNull;
use Illuminate\Foundation\Http\Middleware\TrimStrings;
use Illuminate\Http\Request;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Arr;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Hash;
use Illuminate\Support\Facades\Validator;
use Illuminate\Validation\Rule;
use Illuminate\Validation\ValidationException;

/**
 * An array as pairs (see input_shape.php), with a file's sniffed "type".
 */
function validation_pairs(array $a): array
{
    $out = [];
    foreach ($a as $k => $v) {
        $out[] = [golden_str((string) $k), match (true) {
            is_array($v) => validation_pairs($v),
            is_string($v) => golden_str($v),
            is_int($v) => ['number' => (string) $v],
            is_float($v) => ['number' => (string) $v, 'float' => true],
            $v instanceof UploadedFile => ['file' => [
                'client_name' => golden_str($v->getClientOriginalName()),
                'client_type' => golden_str($v->getClientMimeType()),
                'size' => $v->isValid() ? $v->getSize() : 0,
                'error' => $v->getError(),
                'type' => $v->isValid() ? $v->getMimeType() : '',
            ]],
            default => $v,
        }];
    }

    return $out;
}

/**
 * A route that only knows its parameters, for the form requests that read
 * one ($this->route('uploadSession')).
 */
final class ValidationGoldenRoute
{
    public function __construct(private array $parameters) {}

    public function parameter(string $name, mixed $default = null): mixed
    {
        return $this->parameters[$name] ?? $default;
    }
}

return golden_script(function (): array {
    Artisan::call('migrate', ['--force' => true]);
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));
    $now = Carbon::now();
    DB::table('users')->insert([
        ['id' => 1, 'name' => 'Alice', 'email' => 'alice@example.com', 'password' => Hash::make('correct-horse'), 'role' => 'admin', 'created_at' => $now, 'updated_at' => $now],
        ['id' => 2, 'name' => 'Bob', 'email' => 'bob@example.com', 'password' => Hash::make('other-password'), 'role' => 'member', 'created_at' => $now, 'updated_at' => $now],
    ]);
    DB::table('children')->insert([
        ['id' => 1, 'name' => 'Ada', 'created_at' => $now, 'updated_at' => $now, 'deleted_at' => null],
        ['id' => 2, 'name' => 'Ben', 'created_at' => $now, 'updated_at' => $now, 'deleted_at' => null],
        ['id' => 3, 'name' => 'Cy', 'created_at' => $now, 'updated_at' => $now, 'deleted_at' => $now],
    ]);
    DB::table('tags')->insert([
        ['id' => 1, 'name' => 'beach', 'slug' => 'beach', 'created_at' => $now, 'updated_at' => $now, 'deleted_at' => null],
        ['id' => 2, 'name' => 'old', 'slug' => 'old', 'created_at' => $now, 'updated_at' => $now, 'deleted_at' => $now],
    ]);
    $alice = User::query()->findOrFail(1);

    // Messages.
    $v = Validator::make([], []);
    $messages = [];
    foreach (Arr::dot(trans('validation')) as $key => $line) {
        if (str_starts_with($key, 'custom.') || str_starts_with($key, 'attributes.') || ! is_string($line)) {
            continue;
        }
        preg_match_all('/:([A-Za-z_]+)/', $line, $m);
        $params = [];
        foreach (array_unique($m[1]) as $name) {
            if (! in_array($name, ['attribute', 'ATTRIBUTE', 'Attribute'], true)) {
                $params[$name] = $name.'-value';
            }
        }
        foreach (['email', 'remember_days', 'maintainerEmail', 'Name', 'children.0', 'user.first_name'] as $attribute) {
            $strtr = [];
            foreach ($params as $name => $value) {
                $strtr[':'.$name] = $value;
            }
            $messages[] = [
                'rule' => $key,
                'attribute' => $attribute,
                'params' => (object) $params,
                'message' => strtr($v->makeReplacements($line, $attribute, 'GoldenNone', []), $strtr),
            ];
        }
    }

    // Files.
    $tmp = sys_get_temp_dir();
    $file = function (string $clientName, string $contents, ?string $clientType = null, int $sparse = 0, int $error = UPLOAD_ERR_OK) use ($tmp): UploadedFile {
        $path = tempnam($tmp, 'vf');
        file_put_contents($path, $contents);
        if ($sparse > 0) {
            $h = fopen($path, 'r+');
            ftruncate($h, $sparse);
            fclose($h);
        }

        return new UploadedFile($path, $clientName, $clientType, $error, true);
    };
    $png = base64_decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==');
    $jpeg = "\xFF\xD8\xFF\xE0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xFF\xD9";

    // Running a form.
    $run = function (callable $validate, array $raw, array $files, bool $json, string $method) use ($alice): array {
        Auth::guard('web')->setUser($alice);
        if ($json) {
            $request = Request::create('http://localhost/form', $method, [], [], [], ['CONTENT_TYPE' => 'application/json'], json_encode($raw, JSON_THROW_ON_ERROR));
        } else {
            $request = Request::create('http://localhost/form', $method, $raw, [], $files);
        }
        $request = app(TrimStrings::class)->handle($request, fn (Request $r) => $r);
        $request = app(ConvertEmptyStringsToNull::class)->handle($request, fn (Request $r) => $r);
        $request->setUserResolver(fn () => $alice);
        [$errors, $bag, $data] = $validate($request);

        $out = [];
        foreach ($errors as $key => $list) {
            $out[] = [golden_str((string) $key), array_map('golden_str', array_values($list))];
        }

        return ['raw' => validation_pairs($raw + $files), 'json' => $json, 'method' => $method, 'input' => validation_pairs($data), 'errors' => $out, 'bag' => $bag];
    };
    $formRequest = fn (string $class, array $route = []) => function (Request $request) use ($class, $route, $alice): array {
        $form = $class::createFrom($request);
        $form->setContainer(app())->setRedirector(app('redirect'));
        $form->setUserResolver(fn () => $alice);
        $form->setRouteResolver(fn () => new ValidationGoldenRoute($route));
        try {
            $form->validateResolved();

            return [[], 'default', $form->all()];
        } catch (ValidationException $e) {
            return [$e->errors(), $e->errorBag, $form->all()];
        }
    };
    $inline = fn (array $rules, string $bag = 'default') => function (Request $request) use ($rules, $bag): array {
        try {
            $bag === 'default' ? $request->validate($rules) : $request->validateWithBag($bag, $rules);

            return [[], 'default', $request->all()];
        } catch (ValidationException $e) {
            return [$e->errors(), $e->errorBag, $request->all()];
        }
    };

    $forms = [];
    $form = function (string $route, string $source, callable $validate, array $cases, bool $json = false, string $method = 'POST') use (&$forms, $run): void {
        $out = [];
        $bag = null;
        foreach ($cases as $name => $case) {
            [$raw, $files] = [$case[0], $case[1] ?? []];
            $result = $run($validate, $raw, $files, $json, $method);
            if ($bag !== null && $result['errors'] !== [] && $bag !== $result['bag']) {
                throw new RuntimeException("{$route}: two error bags");
            }
            if ($result['errors'] !== []) {
                $bag = $result['bag'];
            }
            unset($result['bag']);
            $out[] = ['name' => (string) $name] + $result;
        }
        $forms[$route] = ['source' => $source, 'bag' => $bag ?? 'default', 'cases' => $out];
    };

    $long = fn (int $n, string $c = 'a') => str_repeat($c, $n);
    $emails = [
        'plain' => 'a@b.co', 'plus' => 'user.name+tag@example.com', 'quoted' => '"quoted local"@example.com',
        'quoted escape' => '"a\\"b"@example.com', 'double dot' => 'a..b@example.com', 'leading dot' => '.a@example.com',
        'trailing dot' => 'a.@example.com', 'hyphen start' => 'a@-example.com', 'hyphen end' => 'a@example-.com',
        'underscore domain' => 'a@ex_ample.com', 'ip literal' => 'a@[127.0.0.1]', 'ipv6 literal' => 'a@[IPv6:::1]',
        'bad literal' => 'a@[300.1.1.1]', 'unicode local' => 'üñî@example.com', 'unicode domain' => 'a@münchen.de',
        'space' => 'a b@example.com', 'no dot' => 'a@b', 'no local' => '@example.com', 'no domain' => 'a@',
        'comment' => 'a(comment)@example.com', 'domain comment' => 'a@example.com(comment)', 'trailing dot domain' => 'a@example.com.',
        'numeric domain' => 'a@123', 'long label' => 'a@'.$long(64).'.com', 'max label' => 'a@'.$long(63).'.com',
        'long local' => $long(65).'@example.com', 'long total' => 'a@'.implode('.', array_fill(0, 5, $long(50))).'.com',
        'two at' => 'a@b@c.com', 'at in quotes' => '"a@b"@c.com', 'tab inside' => "a\tb@example.com",
        'newline inside' => "a\nb@example.com", 'backslash' => 'a\\b@example.com', 'brackets' => 'a<b>@example.com',
        'symbols' => "!#$%&'*+-/=?^_`{|}~@example.com", 'dot domain start' => 'a@.example.com', 'double dot domain' => 'a@example..com',
        'emoji' => '😀@example.com', 'emoji domain' => 'a@😀.com', 'cr' => "a\r@example.com", 'parens unclosed' => 'a(b@example.com',
        'trimmed' => '  bob@example.com  ', 'only spaces' => '   ', 'upper' => 'ALICE@EXAMPLE.COM', 'punycode' => 'a@xn--mnchen-3ya.de',
        'idn long' => 'a@'.str_repeat('ü', 40).'.de', 'nul' => "a\0b@example.com", 'del' => "a\x7Fb@example.com",
        'IPv6 label' => 'a@IPv6.com', 'ipv6 word' => 'a@ipv6.com', 'colon' => 'a:b@example.com', 'semicolon' => 'a;b@example.com',
        'comma' => 'a,b@example.com', 'quote unclosed' => '"ab@example.com', 'empty quotes' => '""@example.com',
        'dash label' => 'a@a-b-c.example.com', 'digit tld' => 'a@example.123', 'single char' => 'a@b.c',
    ];

    $form('login', LoginRequest::class, $formRequest(LoginRequest::class), [
        'empty' => [[]],
        'blank' => [['email' => '  ', 'password' => '']],
        'ok' => [['email' => 'alice@example.com', 'password' => 'x', 'remember' => 'on']],
        'array email' => [['email' => ['a@b.co'], 'password' => ['x']]],
        ...array_map(fn ($e) => [['email' => $e, 'password' => 'x']], $emails),
    ]);

    $form('invites.accept', AcceptInviteRequest::class, $formRequest(AcceptInviteRequest::class), [
        'empty' => [[]],
        'ok' => [['name' => 'Carol', 'password' => 'long-enough', 'password_confirmation' => 'long-enough']],
        'short and mismatched' => [['name' => $long(256), 'password' => 'short', 'password_confirmation' => 'other']],
        'short' => [['name' => 'C', 'password' => 'short', 'password_confirmation' => 'short']],
        'spaces kept' => [['name' => 'C', 'password' => '  1234  ', 'password_confirmation' => '  1234  ']],
        'unicode length' => [['name' => 'C', 'password' => 'üüüüüüü', 'password_confirmation' => 'üüüüüüü']],
        'no confirmation' => [['name' => 'C', 'password' => 'long-enough']],
        'array password' => [['name' => ['C'], 'password' => ['a', 'b'], 'password_confirmation' => ['a', 'b']]],
        'name 255' => [['name' => $long(255, 'é'), 'password' => 'long-enough', 'password_confirmation' => 'long-enough']],
    ]);

    $form('two-factor.verify', TwoFactorChallengeRequest::class, $formRequest(TwoFactorChallengeRequest::class), [
        'empty' => [[]],
        'ok' => [['code' => '123456', 'recovery' => '1', 'remember' => '0']],
        'bad booleans' => [['code' => ['1'], 'recovery' => 'yes', 'remember' => 'true']],
        'empty booleans' => [['code' => '1', 'recovery' => '', 'remember' => ' ']],
        'array boolean' => [['code' => '1', 'recovery' => ['1']]],
    ]);

    $urls = ['https://example.com', 'http://localhost:8000/path?q=1#f', 'ftp://example.com', 'example.com', 'https://exa mple.com',
        'https://münchen.de/ü', 'https://[::1]/', 'https://user:pass@host.com', 'javascript:alert(1)', 'https://example.com/'.$long(2029),
        'https://example.com/'.$long(2028), 'HTTPS://EXAMPLE.COM', 'https://127.0.0.1', 'https://example.com:99999', 'https://-bad.com',
        'https://a_b.com', 'https://', 'http:/x.com', 'https://example', 'https://example.com/path with space', 'https://e.com/%zz',
        'https://e.com/?q=<x>', 'https://192.168.0.1:8080/x', 'https://xn--mnchen-3ya.de', 'mailto:a@b.co', '//example.com',
        'https://e.com/'.str_repeat('ü', 1100), 'https://e.com#frag ment', 'Https://e.com', 'https://e.com.', 'https://e..com',
        'https://localhost', 'https://[fe80::1%25en0]/', 'https://e.com/\\', "https://e.com/\t", 'https://e.com/a|b',
        'https://😀.com', 'https://e.com:0', 'https://e.com:', 'http://e.com/'."\u{00A0}"];
    $form('url-check', CheckUrlRequest::class, $formRequest(CheckUrlRequest::class), [
        'empty' => [[]],
        'array' => [['url' => ['https://example.com']]],
        ...array_map(fn ($u) => [['url' => $u]], $urls),
    ], false, 'GET');

    $form('uploads.init', InitUploadRequest::class, $formRequest(InitUploadRequest::class), [
        'empty' => [[]],
        'ok' => [['original_filename' => 'a.jpg', 'mime_type' => 'image/jpeg', 'total_size' => 1000, 'total_chunks' => 1]],
        'alias type' => [['original_filename' => 'a.jpg', 'mime_type' => 'image/jpg', 'total_size' => 1, 'total_chunks' => 1]],
        'type from name' => [['original_filename' => 'a.HEIC', 'mime_type' => '', 'total_size' => 1, 'total_chunks' => 1]],
        'codecs' => [['original_filename' => 'a.webm', 'mime_type' => 'video/webm;codecs=vp9', 'total_size' => 1, 'total_chunks' => 1]],
        'unsupported' => [['original_filename' => 'a.txt', 'mime_type' => 'text/plain', 'total_size' => 0, 'total_chunks' => 0]],
        'too big' => [['original_filename' => $long(256), 'mime_type' => 'image/png', 'total_size' => 524288001, 'total_chunks' => 501]],
        'max size' => [['original_filename' => 'a.png', 'mime_type' => 'image/png', 'total_size' => 524288000, 'total_chunks' => 500]],
        'floats' => [['original_filename' => 'a.png', 'mime_type' => 'image/png', 'total_size' => 1.5, 'total_chunks' => 1e3]],
        'big float' => [['original_filename' => 'a.png', 'mime_type' => 'image/png', 'total_size' => 1e15, 'total_chunks' => 2.0]],
        'strings' => [['original_filename' => 'a.png', 'mime_type' => 'image/png', 'total_size' => '100', 'total_chunks' => ' 3 ']],
        'bad strings' => [['original_filename' => 'a.png', 'mime_type' => 'image/png', 'total_size' => '1e3', 'total_chunks' => 'x']],
        'booleans' => [['original_filename' => true, 'mime_type' => false, 'total_size' => true, 'total_chunks' => false]],
        'numbers as names' => [['original_filename' => 123, 'mime_type' => 5, 'total_size' => -1, 'total_chunks' => '-0']],
        'arrays' => [['original_filename' => ['a'], 'mime_type' => ['image/png'], 'total_size' => [1], 'total_chunks' => []]],
        'nulls' => [['original_filename' => null, 'mime_type' => null, 'total_size' => null, 'total_chunks' => null]],
    ], true);

    $session = (object) ['user_id' => 1, 'total_chunks' => 3];
    $form('uploads.chunk', StoreChunkRequest::class, $formRequest(StoreChunkRequest::class, ['uploadSession' => $session]), [
        'empty' => [[]],
        'ok' => [['chunk_index' => '2'], ['chunk' => $file('blob', $png, 'application/octet-stream')]],
        'string chunk' => [['chunk' => 'x', 'chunk_index' => '3']],
        'too big' => [['chunk_index' => '-1'], ['chunk' => $file('blob', '', null, 2 * 1024 * 1024 + 1)]],
        'at limit' => [['chunk_index' => '0'], ['chunk' => $file('blob', '', null, 2 * 1024 * 1024)]],
        'failed upload' => [['chunk_index' => 'x'], ['chunk' => $file('blob', 'x', null, 0, UPLOAD_ERR_INI_SIZE)]],
        'empty file' => [['chunk_index' => '1.0'], ['chunk' => $file('blob', '')]],
    ]);

    $types = ['photo', 'video', 'audio', 'webclip', 'text'];
    $form('search', SearchRequest::class, $formRequest(SearchRequest::class), [
        'empty' => [[]],
        'ok' => [['q' => 'beach', 'types' => ['photo', 'text'], 'from' => '2025-01-01', 'to' => '2025-12-31', 'children' => ['1', '2'], 'user_id' => '1']],
        'long query' => [['q' => $long(201)]],
        'query 200' => [['q' => $long(200, 'ü')]],
        'bad types' => [['types' => ['photo', 'bogus', ['x']]]],
        'type string' => [['types' => 'photo']],
        'to before from' => [['from' => '2025-06-01', 'to' => '2025-05-31']],
        'same day' => [['from' => '2025-06-01', 'to' => '2025-06-01']],
        'bad from' => [['from' => 'yesterday-ish', 'to' => '2025-05-31']],
        'only to' => [['to' => '2025-05-31']],
        'bad children' => [['children' => ['1', 'x', '99', '3', '+2', '1.0', ' 2 ']]],
        'children string' => [['children' => '1']],
        'bad user' => [['user_id' => 'abc']],
        'missing user' => [['user_id' => '99']],
        'negative user' => [['user_id' => '-1']],
        'all types' => [['types' => $types]],
        // Null, which filters() reads as no filter (D80).
        'types empty string' => [['types' => '']],
        'children empty string' => [['children' => '']],
        'compact date' => [['from' => '20260105', 'to' => '1/5/2026']],
        'offset date' => [['from' => '2026-01-05T23:00:00+05:00', 'to' => '2026-01-05 24:00']],
        'word from' => [['from' => 'tomorrow', 'to' => '2026-01-01']],
        // A from that is not a day is not compared with `to`.
        'word after to' => [['from' => 'tomorrow', 'to' => '2000-01-01']],
        'array from' => [['from' => ['2026-01-01'], 'to' => '2025-01-01']],
        'year zero' => [['from' => '0000-01-01', 'to' => '1970-01-01']],
        'impossible from' => [['from' => '2026-02-30', 'to' => '2026-01-01']],
        // timelib's signed date has dashes only.
        'signed dates' => [['from' => '+2026-01-05', 'to' => '+2026/01/05']],
        // After an upper case T a fraction is read only in some forms.
        'fraction' => [['from' => '2026-01-05T12:00:00.5', 'to' => '20260105t12:00:00.5']],
        'fraction, short date' => [['from' => '2026-1-05T12:00:00.5', 'to' => '2026-01-5T12:00:00.5']],
        'fraction, compact date' => [['from' => '20260105T12:00:00.5', 'to' => '20260105T12:0:00.5']],
        'fraction, short time' => [['from' => '2026-01-05T12:0:00.5', 'to' => '2026-01-05T12:00:0.5']],
        'fraction, slashed date' => [['from' => '2026/1/5T12:0:0.5', 'to' => '2026-1-5t12:0:0.5']],
    ], false, 'GET');

    // A GET with a JSON body: a number is a Unix timestamp to after_or_equal.
    $form('search json', SearchRequest::class, $formRequest(SearchRequest::class), [
        'number to before from' => [['from' => '2026-01-01', 'to' => 20260105]],
        'number from' => [['from' => 20260105, 'to' => '2026-01-01']],
        'both numbers' => [['from' => 20260105, 'to' => 20260104]],
        'nulls' => [['types' => null, 'children' => null, 'from' => null, 'to' => null, 'user_id' => null]],
    ], true, 'GET');

    $uuid = '0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f';
    $twentyOne = array_fill(0, 21, $uuid);
    $form('memories.store', StoreMemoryRequest::class, $formRequest(StoreMemoryRequest::class), [
        'empty' => [[]],
        'ok' => [['title' => 'Day', 'memory_date' => '2026-01-15', 'content' => '<p>x</p>', 'clippings' => ['https://example.com'], 'uploads' => [$uuid],
            'children' => ['1', '3'], 'new_children' => ['Dee'], 'tags' => ['1'], 'new_tags' => ['sun']]],
        'clippings filtered' => [['memory_date' => '2026-01-01', 'clippings' => ['', 'https://ok.com', ' ', 'notaurl', 'ftp://x.com', 'https://e.com/'.$long(2040)]]],
        'clippings keyed' => [['memory_date' => '2026-01-01', 'clippings' => ['a' => 'https://ok.com', 'b' => '']]],
        'long title' => [['title' => $long(256), 'memory_date' => '2026-01-15', 'content' => ['x']]],
        'uploads' => [['memory_date' => '2026-01-15', 'uploads' => [$uuid, 'not-a-uuid', '', strtoupper($uuid)]]],
        'too many uploads' => [['memory_date' => '2026-01-15', 'uploads' => $twentyOne]],
        'children and tags' => [['memory_date' => '2026-01-15', 'children' => ['1', 'x', '99', '', '+2'], 'tags' => ['1', '2', 'x', '9'],
            'new_children' => ['', 'Ok', $long(101)], 'new_tags' => [$long(100), ['x']]]],
        'not arrays' => [['memory_date' => '2026-01-15', 'children' => 'x', 'tags' => '1', 'new_children' => 'x', 'new_tags' => 'x', 'media' => 'x']],
        'clippings scalar' => [['memory_date' => '2026-01-15', 'clippings' => 'x']],
        'clippings null' => [['memory_date' => '2026-01-15', 'clippings' => '']],
        'uploads scalar' => [['memory_date' => '2026-01-15', 'uploads' => 'x']],
        'uploads null' => [['memory_date' => '2026-01-15', 'uploads' => '']],
        'new_children null' => [['memory_date' => '2026-01-15', 'new_children' => '']],
        'new_tags null' => [['memory_date' => '2026-01-15', 'new_tags' => '']],
        'new_children scalar' => [['memory_date' => '2026-01-15', 'new_children' => 'x']],
        'new_tags scalar' => [['memory_date' => '2026-01-15', 'new_tags' => 'x']],
        'media keyed' => [['memory_date' => '2026-01-15'], ['media' => ['foo' => $file('a.png', $png, 'image/png'), '5' => $file('b.jpg', $jpeg, 'image/jpeg')]]],
        'media text and uploads' => [['memory_date' => '2026-01-15', 'uploads' => array_fill(0, 15, $uuid), 'media' => array_fill(0, 6, 'x')]],
        'media one file' => [['memory_date' => '2026-01-15'], ['media' => $file('a.png', $png, 'image/png')]],
        'media' => [['memory_date' => '2026-01-15'], ['media' => [
            $file('a.png', $png, 'image/png'), $file('b.jpg', $jpeg, 'image/jpeg'), $file('c.txt', 'hello', 'text/plain'),
            $file('d.php', $png, 'image/png'), $file('e.phtml', $png), $file('f.PNG', $png), $file('big.png', '', 'image/png', 102400 * 1024 + 1),
            $file('fail.png', 'x', 'image/png', 0, UPLOAD_ERR_PARTIAL), $file('edge.jpg', $jpeg, 'image/jpeg', 102400 * 1024),
        ]]],
        'media and uploads over 20' => [['memory_date' => '2026-01-15', 'uploads' => array_fill(0, 15, $uuid)],
            ['media' => array_map(fn ($i) => $file("{$i}.png", $png, 'image/png'), range(1, 6))]],
        'too many media' => [['memory_date' => '2026-01-15'], ['media' => array_map(fn ($i) => $file("{$i}.png", $png, 'image/png'), range(1, 21))]],
        'future date' => [['memory_date' => '2026-01-16']],
        'later today' => [['memory_date' => '2026-01-15 23:59:59']],
        'midnight' => [['memory_date' => '2026-01-15 00:00:00']],
        'dates 1' => [['memory_date' => '01/15/2026']],
        'dates 2' => [['memory_date' => '2026/01/14']],
        'dates 3' => [['memory_date' => '15/01/2026']],
        'dates 4' => [['memory_date' => '2026-02-30']],
        'dates 5' => [['memory_date' => '2025-13-01']],
        'dates 6' => [['memory_date' => 'abc']],
        'dates 7' => [['memory_date' => '2026-01-10T10:00']],
        'dates 8' => [['memory_date' => '2026-01-10T10:00:00Z']],
        'dates 9' => [['memory_date' => '2026-01-10 10:00 +05:00']],
        'dates 10' => [['memory_date' => 'tomorrow']],
        'dates 11' => [['memory_date' => '2026-01-15T00:00:00-01:00']],
        'dates 12' => [['memory_date' => '2026-01-14T23:00:00-02:00']],
        'dates 13' => [['memory_date' => '1/2/26']],
        'dates 14' => [['memory_date' => '2024-02-29']],
        'dates 15' => [['memory_date' => '2025-02-29']],
        'dates 16' => [['memory_date' => '0001-01-01']],
        'dates 17' => [['memory_date' => '2026-1-5']],
        'dates 18' => [['memory_date' => '2026-01-15 24:00']],
        'dates 19' => [['memory_date' => ['2026-01-01']]],
        'dates 20' => [['memory_date' => '12345']],
        'dates 21' => [['memory_date' => '2026-01-10 10:00:00.123456']],
        'dates 22' => [['memory_date' => '2026-01-10 10:00:00 UTC']],
        'dates 23' => [['memory_date' => '15-01-2026']],
        'dates 24' => [['memory_date' => '16.01.2026']],
        'dates 25' => [['memory_date' => '20260114']],
        'dates 26' => [['memory_date' => '2026-01-15T10:00:00+0530']],
        'dates 27' => [['memory_date' => '2026-1-5 1:2:3']],
        'dates 28' => [['memory_date' => '2026-01-15 01:00 +05']],
        'dates 29' => [['memory_date' => '31-02-2026']],
        'dates 30' => [['memory_date' => '20261301']],
        'dates 31' => [['memory_date' => '10 January 2026']],
        'dates 32' => [['memory_date' => '2026-01-10 +1 hour']],
        'dates 33' => [['memory_date' => '2026-01-10 first day of next month']],
        'dates 34' => [['memory_date' => '@1700000000']],
        'dates 35' => [['memory_date' => '2026-01-05']],
    ]);

    $form('settings.account.update', UpdateAccountRequest::class, $formRequest(UpdateAccountRequest::class), [
        'empty' => [[]],
        'same email' => [['name' => 'Alice', 'email' => 'alice@example.com']],
        'new email without password' => [['name' => 'Alice', 'email' => 'new@example.com']],
        'new email wrong password' => [['name' => 'Alice', 'email' => 'new@example.com', 'current_password' => 'nope']],
        'new email right password' => [['name' => 'Alice', 'email' => 'new@example.com', 'current_password' => 'correct-horse']],
        'taken email' => [['name' => 'Alice', 'email' => 'bob@example.com', 'current_password' => 'correct-horse']],
        'taken other case' => [['name' => 'Alice', 'email' => 'BOB@example.com', 'current_password' => 'correct-horse']],
        'bad email' => [['name' => $long(256), 'email' => 'not-an-email', 'current_password' => ' correct-horse ']],
        'long email' => [['name' => 'A', 'email' => $long(250).'@e.co']],
        'same email wrong password' => [['name' => 'A', 'email' => 'alice@example.com', 'current_password' => 'nope']],
        'array name' => [['name' => ['A'], 'email' => ['alice@example.com']]],
        'array current password' => [['name' => 'Alice', 'email' => 'new@example.com', 'current_password' => ['x']]],
        'array current password, same email' => [['name' => 'Alice', 'email' => 'alice@example.com', 'current_password' => ['x']]],
    ]);

    $form('settings.password.update', UpdatePasswordRequest::class, $formRequest(UpdatePasswordRequest::class), [
        'empty' => [[]],
        'ok' => [['current_password' => 'correct-horse', 'password' => 'new-password', 'password_confirmation' => 'new-password']],
        'wrong current' => [['current_password' => 'nope', 'password' => 'short', 'password_confirmation' => 'short']],
        'mismatch' => [['current_password' => 'correct-horse', 'password' => 'new-password', 'password_confirmation' => 'new-passwore']],
        'array new' => [['current_password' => 'correct-horse', 'password' => ['x'], 'password_confirmation' => ['x']]],
        'array current' => [['current_password' => ['x'], 'password' => 'new-password', 'password_confirmation' => 'new-password']],
    ]);

    $form('settings.log-out-other-devices', LogOutOtherDevicesRequest::class, $formRequest(LogOutOtherDevicesRequest::class), [
        'empty' => [[]],
        'wrong' => [['password' => 'nope']],
        'right' => [['password' => 'correct-horse']],
        'array' => [['password' => ['x']]],
    ]);

    $methods = TwoFactorMethod::values();
    $form('two-factor.enable', 'App\Http\Controllers\TwoFactorSettingsController@enable', $inline([
        'method' => ['required', Rule::in($methods)],
        'password' => ['bail', 'required', 'string', 'current_password'],
    ]), [
        'empty' => [[]],
        'ok' => [['method' => 'email', 'password' => 'correct-horse']],
        'bad' => [['method' => 'sms', 'password' => 'nope']],
        'array method' => [['method' => ['email'], 'password' => 'correct-horse']],
        'upper' => [['method' => 'EMAIL', 'password' => 'correct-horse']],
        'array password' => [['method' => 'email', 'password' => ['x']]],
    ]);
    foreach (['disable' => ['two-factor.disable', 'default'], 'regenerateRecoveryCodes' => ['two-factor.recovery-codes', 'regenerate']] as $action => [$route, $bag]) {
        $form($route, "App\\Http\\Controllers\\TwoFactorSettingsController@{$action}", $inline([
            'password' => ['bail', 'required', 'string', 'current_password'],
        ], $bag), [
            'empty' => [[]],
            'wrong' => [['password' => 'nope']],
            'right' => [['password' => 'correct-horse']],
            'array' => [['password' => ['x']]],
        ]);
    }
    $form('two-factor.authenticator.confirm', 'App\Http\Controllers\TwoFactorSettingsController@confirmAuthenticator', $inline([
        'code' => ['required', 'string', 'size:6'],
    ]), [
        'empty' => [[]],
        'ok' => [['code' => '123456']],
        'short' => [['code' => '12345']],
        'long' => [['code' => '1234567']],
        'spaced' => [['code' => ' 123456 ']],
        'unicode' => [['code' => 'üüüüüü']],
        'array' => [['code' => ['123456']]],
    ]);

    $form('settings.maintainer-email.update', UpdateMaintainerEmailRequest::class, $formRequest(UpdateMaintainerEmailRequest::class), [
        'empty' => [[]],
        'blank' => [['maintainer_email' => '']],
        'long' => [['maintainer_email' => $long(250).'@e.co']],
        'array' => [['maintainer_email' => ['a@b.co']]],
        ...array_map(fn ($e) => [['maintainer_email' => $e]], $emails),
    ]);

    $days = ['', '0', '1', '365', '366', 'abc', '1.5', ' 7 ', '+7', '-1', '007', '1e2', '0x1A', ['7'], '٣', '1 000', '9999999999999999999', '-0', '.5', '5.'];
    $form('settings.two-factor-expiration.update', UpdateTwoFactorExpirationRequest::class, $formRequest(UpdateTwoFactorExpirationRequest::class), [
        'empty' => [[]],
        ...array_map(fn ($d) => [['remember_days' => $d]], $days),
    ]);

    $form('settings.users.invite', InviteUserRequest::class, $formRequest(InviteUserRequest::class), [
        'empty' => [[]],
        'ok' => [['name' => 'Carol', 'email' => 'carol@example.com', 'role' => 'member']],
        'taken' => [['name' => 'Bob', 'email' => 'bob@example.com', 'role' => 'owner']],
        'taken other case' => [['name' => 'Bob', 'email' => 'Bob@Example.COM', 'role' => 'member']],
        'bad' => [['name' => $long(256), 'email' => 'nope', 'role' => ['admin']]],
        'long email' => [['name' => 'C', 'email' => $long(250).'@e.co', 'role' => 'admin']],
    ]);

    $form('settings.users.role.update', UpdateUserRoleRequest::class, $formRequest(UpdateUserRoleRequest::class), [
        'empty' => [[]],
        'ok' => [['role' => 'admin']],
        'bad' => [['role' => 'root']],
        'array' => [['role' => ['admin']]],
    ]);

    return ['messages' => $messages, 'forms' => $forms];
});
