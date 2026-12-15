<?php

use App\Models\Memory;
use App\Models\User;

describe('_method override', function () {
    beforeEach(function () {
        $this->actingAs(User::factory()->create());
        $this->memory = Memory::factory()->create();
        $this->uri = '/memories/'.$this->memory->id;
    });

    it('turns a POST into the DELETE it names in a urlencoded body', function (string $method) {
        $this->post($this->uri, ['_method' => $method])
            ->assertRedirect('/');

        expect(Memory::find($this->memory->id))->toBeNull();
    })->with([
        'DELETE' => 'DELETE',
        'lower case' => 'delete',
        'mixed case' => 'DeLeTe',
        'padded with spaces (%20DELETE%20)' => ' DELETE ',
        'padded with tabs and line breaks' => "\t\nDELETE\r\n",
        'padded with Unicode spaces' => "\u{00A0}DELETE\u{2003}",
        'padded with NUL and invisible characters' => "\0\u{FEFF}DELETE\u{200B}\u{200E}\0",
    ]);

    it('turns a POST into PATCH or PUT', function (string $method) {
        $this->post($this->uri, ['_method' => $method], ['Accept' => 'application/json'])
            ->assertStatus(405)
            ->assertJsonPath('message', "The {$method} method is not supported for route memories/{$this->memory->id}. Supported methods: DELETE.");
    })->with(['PATCH', 'PUT']);

    it('keeps a POST a POST for any other value', function (mixed $method) {
        $this->post($this->uri, ['_method' => $method], ['Accept' => 'application/json'])
            ->assertStatus(405)
            ->assertJsonPath('message', "The POST method is not supported for route memories/{$this->memory->id}. Supported methods: DELETE.");

        expect(Memory::find($this->memory->id))->not->toBeNull();
    })->with([
        'GET' => 'GET',
        'HEAD' => 'HEAD',
        'OPTIONS' => 'OPTIONS',
        'CONNECT' => 'CONNECT',
        'TRACE' => 'TRACE',
        'POST' => 'POST',
        'an unknown verb' => 'x',
        'a verb with a space inside' => 'DE LETE',
        'a verb with punctuation' => 'DELETE!',
        'empty' => '',
        'an array' => [['x']],
    ]);

    it('ignores _method in the query string', function () {
        $this->post($this->uri.'?_method=DELETE', [], ['Accept' => 'application/json'])
            ->assertStatus(405);

        expect(Memory::find($this->memory->id))->not->toBeNull();
    });

    it('ignores the X-HTTP-Method-Override header', function () {
        $this->post($this->uri, [], ['Accept' => 'application/json', 'X-HTTP-Method-Override' => 'DELETE'])
            ->assertStatus(405);

        expect(Memory::find($this->memory->id))->not->toBeNull();
    });

    it('ignores _method in a multipart body', function () {
        $this->call('POST', $this->uri, ['_method' => 'DELETE'], [], [], [
            'CONTENT_TYPE' => 'multipart/form-data; boundary=----klog',
            'HTTP_ACCEPT' => 'application/json',
        ])->assertStatus(405);

        expect(Memory::find($this->memory->id))->not->toBeNull();
    });

    it('reads _method from a JSON body', function () {
        $this->postJson($this->uri, ['_method' => ' delete '])
            ->assertRedirect('/');

        expect(Memory::find($this->memory->id))->toBeNull();
    });

    it('ignores a JSON _method that is not a string', function () {
        $this->postJson($this->uri, ['_method' => ['DELETE']])
            ->assertStatus(405);

        expect(Memory::find($this->memory->id))->not->toBeNull();
    });

    it('overrides only a POST', function () {
        $this->patch($this->uri, ['_method' => 'DELETE'], ['Accept' => 'application/json'])
            ->assertStatus(405)
            ->assertJsonPath('message', "The PATCH method is not supported for route memories/{$this->memory->id}. Supported methods: DELETE.");
    });

    it('answers 405 to an overridden method the route does not have', function () {
        $this->post('/memories', ['_method' => 'DELETE'], ['Accept' => 'application/json'])
            ->assertStatus(405)
            ->assertJsonPath('message', fn (string $message): bool => str_starts_with($message, 'The DELETE method is not supported for route memories.'));
    });

    it('cannot skip the CSRF token with _method=GET', function () {
        auth()->logout();
        enforceCsrfTokens();

        $this->post('/login', ['_method' => 'GET'])
            ->assertStatus(419);
    });
});
