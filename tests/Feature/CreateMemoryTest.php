<?php

use App\Models\Child;
use App\Models\Media;
use App\Models\Memory;
use App\Models\Tag;
use App\Models\UploadSession;
use App\Models\User;
use App\Services\UploadStorageException;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\Exceptions;
use Illuminate\Support\Facades\Queue;
use Illuminate\Support\Facades\Storage;
use Illuminate\Support\Str;

describe('create memory', function () {
    it('shows the create form to authenticated users', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful()
            ->assertSee('New Memory')
            ->assertSee('Title');
    });

    it('redirects guests to login', function () {
        $this->get(route('memories.create'))
            ->assertRedirect(route('login'));
    });

    it('stores a memory with a title', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Beach day',
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        expect(Memory::where('title', 'Beach day')->exists())->toBeTrue();
    });

    it('attributes new memories to the authenticated user', function () {
        $user = User::factory()->create();
        User::factory()->create(); // another user that should not get the memory

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Mine',
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        expect(Memory::first()->user_id)->toBe($user->id);
    });

    it('stores a memory without a title', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => null,
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        expect(Memory::count())->toBe(1);
    });

    it('rejects a title longer than 255 characters', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => str_repeat('a', 256),
                'memory_date' => '2026-02-15',
            ])
            ->assertSessionHasErrors('title');

        expect(Memory::count())->toBe(0);
    });

    it('stores the submitted memory_date', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Sunset',
                'memory_date' => '2025-06-15',
            ]);

        expect(Memory::first()->memory_date->format('Y-m-d'))->toBe('2025-06-15');
    });

    it('defaults memory_date to today on the create form', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful()
            ->assertSee('name="memory_date"', false)
            ->assertSee('value="'.now()->format('Y-m-d').'"', false);
    });

    it('requires memory_date', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'No date',
            ])
            ->assertSessionHasErrors('memory_date');

        expect(Memory::count())->toBe(0);
    });

    it('rejects a future memory_date', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Future',
                'memory_date' => now()->addDay()->format('Y-m-d'),
            ])
            ->assertSessionHasErrors('memory_date');

        expect(Memory::count())->toBe(0);
    });

    it('accepts only a Y-m-d memory_date', function (string $date) {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Odd date',
                'memory_date' => $date,
            ])
            ->assertSessionHasErrors(['memory_date' => 'The memory date field must match the format Y-m-d.']);

        expect(Memory::count())->toBe(0);
    })->with([
        'no leading zeros' => '2026-1-5',
        'compact' => '20260114',
        'month name' => '10 January 2026',
        'unix timestamp' => '@1700000000',
    ]);

    it('stores a memory with content', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Formatted note',
                'content' => '<strong>Bold</strong> and <em>italic</em>',
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->content)->toBe('<strong>Bold</strong> and <em>italic</em>');
    });

    it('stores a memory with content but no title', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'content' => 'Just a thought.',
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->title)->toBeNull()
            ->and($memory->content)->toBe('Just a thought.');
    });

    it('rejects content longer than 65535 characters', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'content' => str_repeat('a', 65536),
                'memory_date' => '2026-02-15',
            ])
            ->assertSessionHasErrors('content');

        expect(Memory::count())->toBe(0);
    });

    it('sanitizes HTML content before storing', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'XSS test',
                'content' => '<strong>safe</strong><script>alert(1)</script>',
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->content)->toBe('<strong>safe</strong>alert(1)');
    });

    it('renders content as HTML on the feed', function () {
        $user = User::factory()->create();

        Memory::factory()->create([
            'content' => '<strong>Bold</strong> and <em>italic</em>',
        ]);

        $response = $this->actingAs($user)->get('/');

        $response->assertSuccessful()
            ->assertSee('<strong>Bold</strong> and <em>italic</em>', false);
    });

    it('shows the content editor on the create form', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful()
            ->assertSee('Content')
            ->assertSee('data-rich-editor', false);
    });

    it('renders accessible rich editor attributes', function () {
        $user = User::factory()->create();

        $response = $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful();

        // Contenteditable has proper ARIA attributes
        $response->assertSee('role="textbox"', false);
        $response->assertSee('aria-multiline="true"', false);
        $response->assertSee('aria-label="Content"', false);

        // Toolbar has proper role
        $response->assertSee('role="toolbar"', false);

        // Toolbar buttons have aria-pressed and aria-label
        $response->assertSee('aria-pressed="false"', false);
        $response->assertSee('aria-label="Bold"', false);
        $response->assertSee('aria-label="Italic"', false);
        $response->assertSee('aria-label="Link"', false);
    });

    it('shows the media upload on the create form', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful()
            ->assertSee('Media')
            ->assertSee('data-media-upload', false);
    });

    it('lists the m4a extension in the media input accept attribute', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful()
            ->assertSee('.m4a', false);
    });

    it('stores a memory with an m4a file detected as audio/x-m4a', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->create('Voice memo.m4a', 500, 'audio/x-m4a');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'memory_date' => '2026-02-15',
                'media' => [$file],
            ])
            ->assertSessionHasNoErrors()
            ->assertRedirect('/');

        $media = Memory::first()->media->first();
        expect($media->mime_type)->toBe('audio/mp4')
            ->and($media->type)->toBe('audio');
    });

    it('stores a memory with an uploaded image', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->image('beach.jpg', 640, 480)->size(500);

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Beach day',
                'memory_date' => '2026-02-15',
                'media' => [$file],
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->media)->toHaveCount(1);

        $media = $memory->media->first();
        expect($media->original_filename)->toBe('beach.jpg')
            ->and($media->mime_type)->toBe('image/jpeg')
            ->and($media->type)->toBe('image')
            ->and($media->disk)->toBe('local')
            ->and($media->order)->toBe(0);

        Storage::disk('local')->assertExists($media->path);
    });

    it('stores multiple media files with correct ordering', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $image = UploadedFile::fake()->image('photo.jpg');
        $audio = UploadedFile::fake()->create('song.mp3', 1024, 'audio/mpeg');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Mixed media',
                'memory_date' => '2026-02-15',
                'media' => [$image, $audio],
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->media)->toHaveCount(2);

        $sorted = $memory->media->sortBy('order');
        expect($sorted->first()->order)->toBe(0)
            ->and($sorted->last()->order)->toBe(1);
    });

    it('stores files in the uploads path', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->image('test.jpg');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'memory_date' => '2026-02-15',
                'media' => [$file],
            ]);

        $media = Memory::first()->media->first();
        $now = now();
        $expectedPrefix = sprintf('uploads/%s/%s/', $now->format('Y'), $now->format('m'));

        expect($media->path)->toStartWith($expectedPrefix);
    });

    it('rejects files with unsupported MIME types', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->create('doc.pdf', 100, 'application/pdf');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Bad file',
                'memory_date' => '2026-02-15',
                'media' => [$file],
            ])
            ->assertSessionHasErrors('media.0');

        expect(Memory::count())->toBe(0);
    });

    it('rejects files exceeding the maximum size', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->image('huge.jpg')->size(103424);

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Too big',
                'memory_date' => '2026-02-15',
                'media' => [$file],
            ])
            ->assertSessionHasErrors('media.0');

        expect(Memory::count())->toBe(0);
    });

    it('rejects more than 20 files', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $files = array_map(
            fn () => UploadedFile::fake()->image('photo.jpg')->size(10),
            range(1, 21),
        );

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Too many',
                'memory_date' => '2026-02-15',
                'media' => $files,
            ])
            ->assertSessionHasErrors('media');
    });

    it('stores a memory without media files', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Text only',
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->media)->toHaveCount(0);
    });

    it('derives correct media type from video MIME', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $video = UploadedFile::fake()->create('clip.mp4', 5000, 'video/mp4');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'memory_date' => '2026-02-15',
                'media' => [$video],
            ]);

        $media = Memory::first()->media->first();
        expect($media->type)->toBe('video');
    });

    it('stores a captured WebM video', function () {
        Queue::fake();
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->create('video-20260209-143000.webm', 2000, 'video/webm');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Recorded moment',
                'memory_date' => '2026-02-15',
                'media' => [$file],
            ])
            ->assertRedirect('/');

        $media = Memory::first()->media->first();
        expect($media->mime_type)->toBe('video/webm')
            ->and($media->type)->toBe('video')
            ->and($media->disk)->toBe('local');

        Storage::disk('local')->assertExists($media->path);
    });

    it('stores a captured WebM audio recording', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->create('audio-20260209-143000.webm', 500, 'audio/webm');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Voice note',
                'memory_date' => '2026-02-15',
                'media' => [$file],
            ])
            ->assertRedirect('/');

        $media = Memory::first()->media->first();
        expect($media->mime_type)->toBe('audio/webm')
            ->and($media->type)->toBe('audio')
            ->and($media->disk)->toBe('local');

        Storage::disk('local')->assertExists($media->path);
    });

    it('shows the web clippings repeater on the create form', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful()
            ->assertSee('Web Clippings')
            ->assertSee('data-web-clippings', false);
    });

    it('stores a memory with web clippings', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Bookmarks',
                'memory_date' => '2026-02-15',
                'clippings' => [
                    'https://example.com/article',
                    'https://laravel.com/docs',
                ],
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->webClippings)->toHaveCount(2);

        $urls = $memory->webClippings->pluck('url')->all();
        expect($urls)->toContain('https://example.com/article')
            ->toContain('https://laravel.com/docs');
    });

    it('stores a memory without clippings', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'No links',
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect('/');

        expect(Memory::first()->webClippings)->toHaveCount(0);
    });

    it('rejects invalid clipping URLs', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Bad URL',
                'memory_date' => '2026-02-15',
                'clippings' => ['not-a-url'],
            ])
            ->assertSessionHasErrors('clippings.0');

        expect(Memory::count())->toBe(0);
    });

    it('rejects clipping URLs exceeding 2048 characters', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Long URL',
                'memory_date' => '2026-02-15',
                'clippings' => ['https://example.com/'.str_repeat('a', 2040)],
            ])
            ->assertSessionHasErrors('clippings.0');

        expect(Memory::count())->toBe(0);
    });

    it('strips empty clipping rows before validation', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'With blanks',
                'memory_date' => '2026-02-15',
                'clippings' => ['', 'https://example.com', '', null],
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->webClippings)->toHaveCount(1)
            ->and($memory->webClippings->first()->url)->toBe('https://example.com');
    });

    it('succeeds when all clipping rows are empty', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'All blank clippings',
                'memory_date' => '2026-02-15',
                'clippings' => ['', '', null],
            ])
            ->assertRedirect('/');

        expect(Memory::first()->webClippings)->toHaveCount(0);
    });

    it('shows a global error banner when validation fails', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->from(route('memories.create'))
            ->post(route('memories.store'), [
                'title' => str_repeat('a', 256),
                'memory_date' => '2026-02-15',
            ])
            ->assertRedirect(route('memories.create'))
            ->assertSessionHasErrors('title');

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSee('There were problems with some of the memory info');
    });

    it('does not show the error banner on a fresh create form', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertDontSee('There were problems');
    });

    it('lists the finished uploads again after a validation error', function () {
        $user = User::factory()->create();
        [$photo, $memo] = array_map(fn (array $file): UploadSession => UploadSession::create([
            'user_id' => $user->id,
            'original_filename' => $file[0],
            'mime_type' => $file[1],
            'total_size' => $file[2],
            'total_chunks' => 1,
            'path' => 'uploads/2026/03/'.$file[2],
            'completed_at' => now(),
        ]), [['"beach" <1>.jpg', 'image/jpeg', 5000], ['memo.m4a', 'audio/mp4', 700]]);

        $this->actingAs($user)
            ->from(route('memories.create'))
            ->post(route('memories.store'), [
                'title' => str_repeat('a', 256),
                'memory_date' => '2026-02-15',
                'uploads' => [$memo->id, $photo->id],
            ])
            ->assertRedirect(route('memories.create'));

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSeeInOrder([
                '<data value="'.$memo->id.'" data-name="memo.m4a" data-type="audio/mp4" data-size="700" data-media-upload-old hidden></data>',
                '<data value="'.$photo->id.'" data-name="&quot;beach&quot; &lt;1&gt;.jpg" data-type="image/jpeg" data-size="5000" data-media-upload-old hidden></data>',
            ], false)
            ->assertDontSee('no longer on the server');
    });

    it('says that files are gone for an old upload id that is no finished upload of yours', function (string $case) {
        $user = User::factory()->create();
        $session = UploadSession::create([
            'user_id' => $case === 'another person\'s' ? User::factory()->create()->id : $user->id,
            'original_filename' => 'private-name.jpg',
            'mime_type' => 'image/jpeg',
            'total_size' => 5000,
            'total_chunks' => 1,
            'completed_at' => $case === 'unfinished' ? null : now(),
        ]);
        $id = $case === 'unknown' ? '0190a1b2-0000-7000-8000-000000000000' : $session->id;

        $this->actingAs($user)
            ->from(route('memories.create'))
            ->post(route('memories.store'), [
                'title' => str_repeat('a', 256),
                'memory_date' => '2026-02-15',
                'uploads' => [$id],
            ])
            ->assertRedirect(route('memories.create'));

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSee('Some files are no longer on the server. Add them again.')
            ->assertDontSee('private-name')
            ->assertDontSee('data-media-upload-old', false);
    })->with(['unknown', 'unfinished', 'another person\'s']);

    it('says nothing about uploads on a fresh create form', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertDontSee('no longer on the server')
            ->assertDontSee('data-media-upload-old', false);
    });

    it('stores a memory with clippings and media together', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $file = UploadedFile::fake()->image('photo.jpg');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Full memory',
                'content' => '<p>Great day</p>',
                'memory_date' => '2026-02-15',
                'media' => [$file],
                'clippings' => ['https://example.com'],
            ])
            ->assertRedirect('/');

        $memory = Memory::first();
        expect($memory->media)->toHaveCount(1)
            ->and($memory->webClippings)->toHaveCount(1)
            ->and($memory->content)->not->toBeEmpty();
    });

    it('renders the create form when old input has the wrong shape', function (array $input, string $kept) {
        $user = User::factory()->create();
        Child::factory()->create(['name' => 'Ada']);
        Tag::factory()->create(['name' => 'beach']);

        $this->actingAs($user)
            ->from(route('memories.create'))
            ->post(route('memories.store'), array_merge([
                'title' => str_repeat('a', 256),
                'memory_date' => '2026-02-15',
            ], $input))
            ->assertRedirect(route('memories.create'));

        $response = $this->actingAs($user)
            ->get(route('memories.create'))
            ->assertSuccessful()
            ->assertSee('There were problems with some of the memory info');

        if ($kept !== '') {
            $response->assertSee($kept, false);
        }

        expect(Memory::count())->toBe(0);
    })->with([
        'title array' => [['title' => ['x']], ''],
        'memory_date array' => [['memory_date' => ['2026-02-15']], ''],
        'content array' => [['content' => ['x']], ''],
        'children string' => [['children' => 'x'], ''],
        'children empty' => [['children' => ''], ''],
        'tags string' => [['tags' => '1'], ''],
        'tags empty' => [['tags' => ''], ''],
        'new_children string' => [['new_children' => 'x'], ''],
        'new_children empty' => [['new_children' => ''], ''],
        'new_children nested' => [['new_children' => ['Dee', ['x']]], 'value="Dee"'],
        'new_tags string' => [['new_tags' => 'x'], ''],
        'new_tags empty' => [['new_tags' => ''], ''],
        'new_tags nested' => [['new_tags' => ['sun', ['x']]], 'value="sun"'],
        'uploads string' => [['uploads' => 'x'], ''],
        'uploads nested' => [['uploads' => [['x']]], ''],
    ]);

    it('numbers media from zero whatever the field keys', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $uploads = collect(['upload-a.jpg', 'upload-b.jpg'])->map(fn (string $name) => UploadSession::create([
            'user_id' => $user->id,
            'original_filename' => $name,
            'mime_type' => 'image/jpeg',
            'total_size' => 15,
            'total_chunks' => 1,
            'received_chunks' => 1,
            'received_chunk_indices' => [0],
            'completed_at' => now(),
            'path' => 'uploads/2026/03/'.Str::uuid()->toString().'.jpg',
        ]));

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'memory_date' => '2026-02-15',
                'media' => [
                    'foo' => UploadedFile::fake()->image('first.jpg'),
                    5 => UploadedFile::fake()->image('second.jpg'),
                ],
                'uploads' => [
                    'bar' => $uploads[0]->id,
                    7 => $uploads[1]->id,
                ],
            ])
            ->assertRedirect('/');

        expect(Memory::sole()->media->pluck('order', 'original_filename')->all())->toBe([
            'upload-a.jpg' => 0,
            'upload-b.jpg' => 1,
            'first.jpg' => 0,
            'second.jpg' => 1,
        ]);
    });

    it('brings back the typed clipping addresses after a validation error', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->from(route('memories.create'))
            ->post(route('memories.store'), [
                'title' => str_repeat('a', 256),
                'memory_date' => '2026-02-15',
                'clippings' => ['https://example.com/?a=1&b=2', '', 'not a url', 'ftp://example.com/file'],
            ])
            ->assertRedirect(route('memories.create'))
            ->assertSessionHasErrors(['title', 'clippings.1']);

        $html = $this->actingAs($user)->get(route('memories.create'))->assertSuccessful()->getContent();

        expect($html)
            ->toContain('<data value="https://example.com/?a=1&amp;b=2" data-web-clippings-old hidden></data>')
            ->toContain('<data value="not a url" data-web-clippings-old hidden></data>')
            ->toContain('<data value="ftp://example.com/file" data-web-clippings-old hidden></data>')
            ->and(substr_count($html, 'data-web-clippings-old'))->toBe(3);
    });

    it('brings back only text from hostile clipping input', function () {
        $user = User::factory()->create();

        $this->actingAs($user)
            ->from(route('memories.create'))
            ->post(route('memories.store'), [
                'memory_date' => '2026-02-15',
                'clippings' => [['nested' => ['deeper']], '"><script>alert(1)</script>', ...array_fill(0, 998, 'x')],
            ])
            ->assertRedirect(route('memories.create'));

        $html = $this->actingAs($user)->get(route('memories.create'))->assertSuccessful()->getContent();

        expect($html)
            ->toContain('value="&quot;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"')
            ->not->toContain('<script>alert(1)')
            ->and(substr_count($html, 'data-web-clippings-old'))->toBe(999);
    });

    it('saves nothing when a file sent with the form cannot be written', function () {
        Storage::fake('local');
        Exceptions::fake();
        $user = User::factory()->create();

        // A folder where the second file is to go makes its write fail.
        $uuids = [Str::uuid(), Str::uuid()];
        Storage::disk('local')->makeDirectory('uploads/'.now()->format('Y/m').'/'.$uuids[1].'.jpg/in-the-way');
        Str::createUuidsUsingSequence($uuids);

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'memory_date' => '2026-02-15',
                'media' => [UploadedFile::fake()->image('first.jpg'), UploadedFile::fake()->image('second.jpg')],
            ])
            ->assertStatus(500);
        Str::createUuidsNormally();

        expect(Memory::withTrashed()->count())->toBe(0)
            ->and(Media::withTrashed()->count())->toBe(0)
            ->and(Storage::disk('local')->allFiles())->toBe([]);
        Exceptions::assertReported(
            fn (UploadStorageException $e) => $e->getMessage() === 'Could not write the uploaded file',
        );
    });
});
