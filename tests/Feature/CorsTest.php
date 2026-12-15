<?php

describe('CORS', function () {
    it('answers a preflight on api/* as any unknown path, without CORS headers', function () {
        $headers = ['Origin' => 'http://evil.example', 'Access-Control-Request-Method' => 'POST'];

        $preflight = $this->withHeaders($headers)->options('/api/x');
        $unknown = $this->withHeaders($headers)->options('/some-other-unknown');

        $preflight->assertNotFound();
        expect($preflight->getContent())->toBe($unknown->getContent());

        foreach ([$preflight, $unknown] as $response) {
            expect(collect($response->headers->keys())->filter(fn (string $name): bool => str_starts_with($name, 'access-control-')))
                ->toBeEmpty();
        }
    });
});
