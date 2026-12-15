<?php

use Illuminate\Cookie\CookieValuePrefix;
use Illuminate\Testing\TestResponse;

/**
 * POST a failing login, by default with the valid `_token`: a passed CSRF check redirects back.
 *
 * @param  array<string, string>  $headers
 * @param  array<string, string>  $data
 */
function postLogin(string $url, array $headers = [], array $data = ['_token' => 'valid-token']): TestResponse
{
    return test()->post($url, $data + ['email' => 'nobody@example.com', 'password' => 'wrong'], $headers);
}

describe('CSRF', function () {
    beforeEach(function () {
        enforceCsrfTokens();
        $this->withSession(['_token' => 'valid-token']);
    });

    describe('Sec-Fetch-Site', function () {
        it('passes same-origin and none', function (string $site) {
            postLogin('/login', ['Sec-Fetch-Site' => $site, 'Origin' => 'http://evil.example'])
                ->assertRedirect();
        })->with(['same-origin', 'none']);

        it('refuses any other value even with a valid token', function (string $site) {
            postLogin('/login', ['Sec-Fetch-Site' => $site])
                ->assertStatus(419);
        })->with(['cross-site', 'same-site', 'SAME-ORIGIN', 'unknown']);

        it('passes a cross-site request whose Origin is exactly APP_URL', function () {
            postLogin('http://klog.example/login', ['Sec-Fetch-Site' => 'cross-site', 'Origin' => 'http://localhost'])
                ->assertRedirect();
        });

        it('refuses a cross-site request whose Origin only matches the Host', function () {
            postLogin('http://klog.example/login', ['Sec-Fetch-Site' => 'cross-site', 'Origin' => 'http://klog.example'])
                ->assertStatus(419);
        });

        it('answers JSON with the CSRF message', function () {
            $this->postJson('/login', ['_token' => 'valid-token'], ['Sec-Fetch-Site' => 'cross-site'])
                ->assertStatus(419)
                ->assertJsonPath('message', 'CSRF token mismatch.');
        });
    });

    describe('Origin without Sec-Fetch-Site', function () {
        it('passes an Origin whose host is the Host header', function (string $url, string $origin) {
            postLogin($url, ['Origin' => $origin])
                ->assertRedirect();
        })->with([
            'Host and APP_URL' => ['/login', 'http://localhost'],
            'Host only' => ['http://klog.example/login', 'http://klog.example'],
            'Host with another scheme, as Go compares hosts only' => ['/login', 'https://localhost'],
        ]);

        it('passes an Origin that is exactly APP_URL on another Host', function () {
            postLogin('http://klog.example/login', ['Origin' => 'http://localhost'])
                ->assertRedirect();
        });

        it('refuses any other Origin even with a valid token', function (string $url, string $origin) {
            postLogin($url, ['Origin' => $origin])
                ->assertStatus(419);
        })->with([
            'another host' => ['/login', 'http://evil.example'],
            'another port' => ['/login', 'http://localhost:8000'],
            'upper case, as Go compares exactly' => ['/login', 'http://LOCALHOST'],
            'a longer host' => ['/login', 'http://localhost.evil.example'],
            'an opaque origin' => ['/login', 'null'],
            'APP_URL with another scheme on another Host' => ['http://klog.example/login', 'https://localhost'],
        ]);
    });

    it('passes a request with neither header to the token check', function () {
        postLogin('/login')->assertRedirect();
        postLogin('/login', [], ['_token' => 'wrong-token'])->assertStatus(419);
    });

    it('still needs the token when the headers pass', function () {
        postLogin('/login', ['Sec-Fetch-Site' => 'same-origin'], [])
            ->assertStatus(419);
    });

    it('accepts the token from the X-CSRF-TOKEN header', function () {
        postLogin('/login', ['X-CSRF-TOKEN' => 'valid-token'], [])
            ->assertRedirect();
    });

    it('refuses a token sent only in X-XSRF-TOKEN', function () {
        $encrypter = app('encrypter');
        $header = $encrypter->encrypt(CookieValuePrefix::create('XSRF-TOKEN', $encrypter->getKey()).'valid-token', false);

        postLogin('/login', ['X-XSRF-TOKEN' => $header], [])
            ->assertStatus(419);
    });

    it('sets no XSRF-TOKEN cookie', function () {
        $this->get('/login')->assertSuccessful()->assertCookieMissing('XSRF-TOKEN');
        postLogin('/login')->assertRedirect()->assertCookieMissing('XSRF-TOKEN');
    });

    it('lets a GET with cross-site headers through', function () {
        $this->get('/login', ['Sec-Fetch-Site' => 'cross-site', 'Origin' => 'http://evil.example'])
            ->assertSuccessful();
    });
});
