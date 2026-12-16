<?php

use App\Models\User;
use Illuminate\Support\Facades\Route;

describe('local disk serve routes', function () {
    it('does not register the framework storage routes', function () {
        expect(Route::has('storage.local'))->toBeFalse()
            ->and(Route::has('storage.local.upload'))->toBeFalse();
    });

    it('answers GET /storage/x like any other unknown path for a guest', function () {
        $unknown = $this->get('/no-such-page');
        $storage = $this->get('/storage/x');

        expect($storage->status())->toBe($unknown->status())
            ->and($storage->headers->get('Content-Type'))->toBe($unknown->headers->get('Content-Type'))
            ->and($storage->getContent())->toBe($unknown->getContent());
    });

    it('answers GET /storage/x like any other unknown path for a logged-in user', function () {
        $user = User::factory()->create();

        $unknown = $this->actingAs($user)->get('/no-such-page');
        $storage = $this->actingAs($user)->get('/storage/x');

        expect($storage->status())->toBe($unknown->status())
            ->and($storage->headers->get('Content-Type'))->toBe($unknown->headers->get('Content-Type'))
            ->and($storage->getContent())->toBe($unknown->getContent());
    });

    it('answers POST, PUT and OPTIONS on /storage/x like any other unknown path', function (string $method) {
        $unknown = $this->call($method, '/no-such-page');
        $storage = $this->call($method, '/storage/x');

        expect($storage->status())->toBe($unknown->status())
            ->and($storage->headers->get('Allow'))->toBe($unknown->headers->get('Allow'));
    })->with(['POST', 'PUT', 'OPTIONS']);
});
