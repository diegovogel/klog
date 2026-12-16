<?php

use App\Models\Media;
use App\Models\Memory;
use App\Models\User;
use App\Models\WebClipping;
use Illuminate\Support\Facades\DB;

describe('StoreMemoryRequest validation', function () {
    beforeEach(function () {
        $this->user = User::factory()->create();
    });

    it('accepts https clipping URLs', function () {
        $response = $this->actingAs($this->user)->post(route('memories.store'), [
            'memory_date' => now()->toDateString(),
            'clippings' => ['https://example.com/article'],
        ]);

        $response->assertSessionDoesntHaveErrors('clippings.0');
    });

    it('accepts http clipping URLs', function () {
        $response = $this->actingAs($this->user)->post(route('memories.store'), [
            'memory_date' => now()->toDateString(),
            'clippings' => ['http://example.com/article'],
        ]);

        $response->assertSessionDoesntHaveErrors('clippings.0');
    });

    it('rejects javascript: clipping URLs', function () {
        $response = $this->actingAs($this->user)->post(route('memories.store'), [
            'memory_date' => now()->toDateString(),
            'clippings' => ['javascript:alert(1)'],
        ]);

        $response->assertSessionHasErrors('clippings.0');
    });

    it('rejects data: clipping URLs', function () {
        $response = $this->actingAs($this->user)->post(route('memories.store'), [
            'memory_date' => now()->toDateString(),
            'clippings' => ['data:text/html,<script>alert(1)</script>'],
        ]);

        $response->assertSessionHasErrors('clippings.0');
    });

    it('rejects scalar clippings and uploads with a validation message', function () {
        $response = $this->actingAs($this->user)->post(route('memories.store'), [
            'memory_date' => now()->toDateString(),
            'clippings' => 'x',
            'uploads' => 'x',
            'new_children' => 'x',
            'new_tags' => 'x',
        ]);

        $response->assertSessionHasErrors([
            'clippings' => 'The clippings field must be an array.',
            'uploads' => 'The uploads field must be an array.',
            'new_children' => 'The new children field must be an array.',
            'new_tags' => 'The new tags field must be an array.',
        ]);
        expect(Memory::count())->toBe(0);
    });

    it('stores the memory when list fields are sent empty', function () {
        $response = $this->actingAs($this->user)->post(route('memories.store'), [
            'memory_date' => now()->toDateString(),
            'clippings' => '',
            'uploads' => '',
            'new_children' => '',
            'new_tags' => '',
            'children' => '',
            'tags' => '',
        ]);

        $response->assertSessionHasNoErrors()->assertRedirect('/');
        expect(Memory::count())->toBe(1)
            ->and(Media::count())->toBe(0)
            ->and(WebClipping::count())->toBe(0)
            ->and(DB::table('child_memory')->count())->toBe(0)
            ->and(DB::table('memory_tag')->count())->toBe(0);
    });
});
