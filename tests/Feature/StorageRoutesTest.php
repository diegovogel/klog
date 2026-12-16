<?php

use App\Models\User;
use Illuminate\Support\Facades\Route;

describe('local disk serve routes', function () {
    it('does not register the framework storage routes', function () {
        expect(Route::has('storage.local'))->toBeFalse()
            ->and(Route::has('storage.local.upload'))->toBeFalse();
    });

    it('answers GET /storage/x like any other unknown path', function (bool $signedIn) {
        if ($signedIn) {
            $this->actingAs(User::factory()->create());
        }

        $unknown = $this->get('/no-such-page');
        $storage = $this->get('/storage/x');

        expect($storage->status())->toBe($unknown->status())
            ->and($storage->headers->get('Content-Type'))->toBe($unknown->headers->get('Content-Type'))
            ->and($storage->getContent())->toBe($unknown->getContent());
    })->with(['for a guest' => false, 'for a signed-in user' => true]);

    it('answers POST, PUT and OPTIONS on /storage/x like any other unknown path', function (string $method) {
        $unknown = $this->call($method, '/no-such-page');
        $storage = $this->call($method, '/storage/x');

        expect($storage->status())->toBe($unknown->status())
            ->and($storage->headers->get('Allow'))->toBe($unknown->headers->get('Allow'));
    })->with(['POST', 'PUT', 'OPTIONS']);
});
