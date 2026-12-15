<?php

use Illuminate\Support\Facades\Route;

describe('redirect back', function () {
    beforeEach(function () {
        Route::middleware('web')->post('/test/back', fn () => back());
    });

    it('goes to a same-origin Referer', function (string $referer) {
        $this->withSession(['_previous' => ['url' => 'http://localhost/previous']])
            ->post('/test/back', [], ['Referer' => $referer])
            ->assertRedirect($referer);
    })->with([
        'path and query' => 'http://localhost/settings?tab=account',
        'explicit default port' => 'http://localhost:80/settings',
        'upper-case scheme and host' => 'HTTP://LOCALHOST/settings',
    ]);

    it('goes to the session previous URL when the Referer is not same origin', function (string $referer) {
        $this->withSession(['_previous' => ['url' => 'http://localhost/previous']])
            ->post('/test/back', [], ['Referer' => $referer])
            ->assertRedirect('http://localhost/previous');
    })->with([
        'another host' => 'http://evil.example/settings',
        'another scheme' => 'https://localhost/settings',
        'another port' => 'http://localhost:8080/settings',
        'a host that starts with the same name' => 'http://localhost.evil.example/settings',
        'protocol-relative' => '//evil.example/settings',
        'a relative path' => '/settings',
        'userinfo' => 'http://user@localhost/settings',
        'a backslash before the userinfo' => 'http://evil.example\\@localhost/settings',
        'another scheme with the same host' => 'ftp://localhost/settings',
    ]);

    it('goes to the session previous URL without a Referer', function () {
        $this->withSession(['_previous' => ['url' => 'http://localhost/previous']])
            ->post('/test/back')
            ->assertRedirect('http://localhost/previous');
    });

    it('goes to the root without a same-origin Referer or a previous URL', function () {
        $this->post('/test/back', [], ['Referer' => 'http://evil.example/settings'])
            ->assertRedirect('/');
    });

    it('sends a failed form back to a same-origin Referer only', function () {
        $this->post('/login', [], ['Referer' => 'http://localhost/login'])
            ->assertRedirect('http://localhost/login')
            ->assertSessionHasErrors('email');

        $this->post('/login', [], ['Referer' => 'http://evil.example/login'])
            ->assertRedirect('/')
            ->assertSessionHasErrors('email');
    });
});
