<?php

use App\Http\Controllers\UploadController;
use App\Http\Requests\CancelUploadRequest;
use App\Models\Media;
use App\Models\Memory;
use App\Models\UploadSession;
use App\Models\User;
use App\Services\UploadCleanupService;
use App\Services\UploadStorageException;
use Illuminate\Database\Eloquent\ModelNotFoundException;
use Illuminate\Database\QueryException;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Exceptions;
use Illuminate\Support\Facades\Storage;
use Illuminate\Support\Sleep;
use Illuminate\Support\Str;
use Illuminate\Testing\TestResponse;
use Ramsey\Uuid\Uuid;

/**
 * Upload a whole file as the one chunk of a new session, as a signed-in user.
 *
 * @return array{0: UploadSession, 1: TestResponse}
 */
function uploadSingleChunk(string $contents, string $claimedMime, string $filename): array
{
    $user = User::factory()->create();
    $session = UploadSession::create([
        'user_id' => $user->id,
        'original_filename' => $filename,
        'mime_type' => $claimedMime,
        'total_size' => strlen($contents),
        'total_chunks' => 1,
    ]);

    $response = test()->actingAs($user)->postJson(route('uploads.chunk', $session), [
        'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', $contents),
        'chunk_index' => 0,
    ]);

    return [$session, $response];
}

/**
 * Create an upload session of the given size and chunk count for a user.
 *
 * @param  array<string, mixed>  $attributes
 */
function createChunkSession(User $user, int $totalSize, int $totalChunks, array $attributes = []): UploadSession
{
    return UploadSession::create([
        'user_id' => $user->id,
        'original_filename' => 'photo.jpg',
        'mime_type' => 'image/jpeg',
        'total_size' => $totalSize,
        'total_chunks' => $totalChunks,
        ...$attributes,
    ]);
}

describe('chunked upload', function () {
    describe('init', function () {
        it('creates an upload session', function () {
            $user = User::factory()->create();

            $this->actingAs($user)
                ->postJson(route('uploads.init'), [
                    'original_filename' => 'beach.jpg',
                    'mime_type' => 'image/jpeg',
                    'total_size' => 5000000,
                    'total_chunks' => 3,
                ])
                ->assertCreated()
                ->assertJsonStructure(['upload_id']);

            expect(UploadSession::count())->toBe(1);

            $session = UploadSession::first();
            expect($session->original_filename)->toBe('beach.jpg')
                ->and($session->mime_type)->toBe('image/jpeg')
                ->and($session->total_size)->toBe(5000000)
                ->and($session->total_chunks)->toBe(3)
                ->and($session->received_chunks)->toBe(0)
                ->and($session->user_id)->toBe($user->id);
        });

        it('rejects unsupported MIME types', function () {
            $user = User::factory()->create();

            $this->actingAs($user)
                ->postJson(route('uploads.init'), [
                    'original_filename' => 'doc.pdf',
                    'mime_type' => 'application/pdf',
                    'total_size' => 1000,
                    'total_chunks' => 1,
                ])
                ->assertUnprocessable()
                ->assertJsonValidationErrors('mime_type');
        });

        it('strips codec parameters from MIME types', function () {
            $user = User::factory()->create();

            $this->actingAs($user)
                ->postJson(route('uploads.init'), [
                    'original_filename' => 'recording.mp4',
                    'mime_type' => 'audio/mp4;codecs=mp4a.40.2',
                    'total_size' => 50000,
                    'total_chunks' => 1,
                ])
                ->assertCreated();

            $session = UploadSession::first();
            expect($session->mime_type)->toBe('audio/mp4');
        });

        it('normalizes the audio/x-m4a type macOS reports for m4a files', function () {
            $user = User::factory()->create();

            $this->actingAs($user)
                ->postJson(route('uploads.init'), [
                    'original_filename' => 'Voice memo.m4a',
                    'mime_type' => 'audio/x-m4a',
                    'total_size' => 50000,
                    'total_chunks' => 1,
                ])
                ->assertCreated();

            expect(UploadSession::first()->mime_type)->toBe('audio/mp4');
        });

        it('infers the MIME type from the extension when the browser reports none', function () {
            $user = User::factory()->create();

            $this->actingAs($user)
                ->postJson(route('uploads.init'), [
                    'original_filename' => 'Voice memo.m4a',
                    'mime_type' => '',
                    'total_size' => 50000,
                    'total_chunks' => 1,
                ])
                ->assertCreated();

            expect(UploadSession::first()->mime_type)->toBe('audio/mp4');
        });

        it('returns validation errors instead of crashing on non-string fields', function (array $payload, string $errorField) {
            $user = User::factory()->create();

            $this->actingAs($user)
                ->postJson(route('uploads.init'), array_merge([
                    'original_filename' => 'Voice memo.m4a',
                    'mime_type' => 'audio/mp4',
                    'total_size' => 50000,
                    'total_chunks' => 1,
                ], $payload))
                ->assertUnprocessable()
                ->assertJsonValidationErrors($errorField);
        })->with([
            'array filename with empty type' => [['original_filename' => ['a.m4a'], 'mime_type' => ''], 'original_filename'],
            'array filename with missing type' => [['original_filename' => ['a.m4a'], 'mime_type' => null], 'original_filename'],
            'array mime type' => [['mime_type' => ['audio/mp4']], 'mime_type'],
        ]);

        it('rejects an empty MIME type with an unsupported extension', function () {
            $user = User::factory()->create();

            $this->actingAs($user)
                ->postJson(route('uploads.init'), [
                    'original_filename' => 'notes.pdf',
                    'mime_type' => '',
                    'total_size' => 50000,
                    'total_chunks' => 1,
                ])
                ->assertUnprocessable()
                ->assertJsonValidationErrors('mime_type');
        });

        it('rejects files exceeding the configured max size', function () {
            $user = User::factory()->create();

            $maxSize = config('klog.uploads.max_file_size', 500 * 1024 * 1024);

            $this->actingAs($user)
                ->postJson(route('uploads.init'), [
                    'original_filename' => 'huge.mp4',
                    'mime_type' => 'video/mp4',
                    'total_size' => $maxSize + 1,
                    'total_chunks' => 250,
                ])
                ->assertUnprocessable()
                ->assertJsonValidationErrors('total_size');
        });

        it('requires authentication', function () {
            $this->postJson(route('uploads.init'), [
                'original_filename' => 'beach.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => 5000,
                'total_chunks' => 1,
            ])->assertUnauthorized();
        });
    });

    describe('chunk', function () {
        // A test that freezes the UUIDs and fails must not leave them frozen.
        afterEach(fn () => Str::createUuidsNormally());

        it('accepts a chunk and stores it', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'video.mp4',
                'mime_type' => 'video/mp4',
                'total_size' => 4000000,
                'total_chunks' => 2,
            ]);

            $chunk = UploadedFile::fake()->create('chunk.bin', 2000);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk,
                    'chunk_index' => 0,
                ])
                ->assertSuccessful()
                ->assertJson(['received' => 1, 'total' => 2, 'complete' => false]);

            Storage::disk('local')->assertExists($session->chunksDirectory().'0.part');
        });

        it('increments received chunks counter', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'video.mp4',
                'mime_type' => 'video/mp4',
                'total_size' => 4000000,
                'total_chunks' => 2,
            ]);

            $chunk = UploadedFile::fake()->create('chunk.bin', 2000);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk,
                    'chunk_index' => 0,
                ]);

            $session->refresh();
            expect($session->received_chunks)->toBe(1)
                ->and($session->received_chunk_indices)->toBe([0]);
        });

        it('handles duplicate chunk indices idempotently', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'video.mp4',
                'mime_type' => 'video/mp4',
                'total_size' => 4000000,
                'total_chunks' => 2,
            ]);

            $chunk = UploadedFile::fake()->create('chunk.bin', 2000);

            // Send the same chunk index twice
            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk,
                    'chunk_index' => 0,
                ]);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->create('chunk.bin', 2000),
                    'chunk_index' => 0,
                ]);

            $session->refresh();
            expect($session->received_chunks)->toBe(1);
        });

        it('assembles the file when all chunks are received', function () {
            Storage::fake('local');
            $user = User::factory()->create();

            $jpeg = UploadedFile::fake()->image('photo.jpg', 40, 40)->getContent();
            $chunk1Content = substr($jpeg, 0, intdiv(strlen($jpeg), 2));
            $chunk2Content = substr($jpeg, intdiv(strlen($jpeg), 2));
            $chunk1 = UploadedFile::fake()->createWithContent('chunk.bin', $chunk1Content);
            $chunk2 = UploadedFile::fake()->createWithContent('chunk.bin', $chunk2Content);

            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'photo.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => strlen($chunk1Content) + strlen($chunk2Content),
                'total_chunks' => 2,
            ]);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk1,
                    'chunk_index' => 0,
                ]);

            $response = $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk2,
                    'chunk_index' => 1,
                ]);

            $response->assertJson(['complete' => true]);

            $session->refresh();
            expect($session->completed_at)->not->toBeNull()
                ->and($session->path)->toStartWith('uploads/')
                ->and($session->path)->toEndWith('.jpg');

            Storage::disk('local')->assertExists($session->path);
        });

        it('rejects a file whose contents are not a supported format, whatever type it claims', function (string $contents, string $claimed) {
            Storage::fake('local');

            [$session, $response] = uploadSingleChunk($contents, $claimed, 'clip.mov');

            $response->assertUnprocessable()
                ->assertJsonValidationErrors(['chunk' => 'supported image, video, or audio format']);

            expect(UploadSession::find($session->id))->toBeNull()
                ->and(Storage::disk('local')->allFiles())->toBe([]);
        })->with([
            'an FFmpeg concat list sent as a QuickTime video' => ["ffconcat version 1.0\nfile victim.mp4\n", 'video/quicktime'],
            'an HLS playlist sent as a WebM video' => ["#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10,\nhttp://127.0.0.1/\n#EXT-X-ENDLIST\n", 'video/webm'],
            'an SVG sent as a HEIC photo' => ['<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>', 'image/heic'],
            'an MVG drawing sent as an AVIF photo' => ["push graphic-context\nviewbox 0 0 1 1\nimage over 0,0 0,0 'text:/etc/passwd'\npop graphic-context\n", 'image/avif'],
        ]);

        it('stores the type the contents show, not the one the client claimed', function () {
            Storage::fake('local');
            $jpeg = UploadedFile::fake()->image('photo.jpg', 20, 20)->getContent();

            [$session, $response] = uploadSingleChunk($jpeg, 'image/heic', 'photo.heic');

            $response->assertSuccessful()->assertJson(['complete' => true]);

            $session->refresh();
            expect($session->mime_type)->toBe('image/jpeg')
                ->and($session->path)->toEndWith('.jpg')
                ->and(Storage::disk('local')->get($session->path))->toBe($jpeg)
                ->and(Storage::disk('local')->allFiles())->toBe([$session->path]);
        });

        it('keeps an audio claim for an audio-only WebM, which finfo calls video', function () {
            Storage::fake('local');
            // A WebM EBML header: finfo reads the container, not the tracks.
            $webm = hex2bin('1a45dfa39f4286810142f7810142f2810442f381084282847765626d42878104428581021853806701ffffffffffffff');

            [$session, $response] = uploadSingleChunk($webm, 'audio/webm', 'note.webm');

            $response->assertSuccessful();

            $session->refresh();
            expect((new finfo(FILEINFO_MIME_TYPE))->buffer($webm))->toBe('video/webm')
                ->and($session->mime_type)->toBe('audio/webm')
                ->and($session->path)->toEndWith('.webm');
        });

        it('records no chunk whose write fails and keeps the earlier copy', function () {
            Storage::fake('local');
            Exceptions::fake();
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'photo.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => 1000,
                'total_chunks' => 2,
            ]);
            $disk = Storage::disk('local');
            $disk->put($session->chunksDirectory().'0.part', 'earlier copy');
            // A folder where the chunk is first written makes the write fail.
            $disk->makeDirectory($session->chunksDirectory().'0.part.tmp/in-the-way');

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session->id), [
                    'chunk_index' => 0,
                    'chunk' => UploadedFile::fake()->createWithContent('chunk', 'new copy'),
                ])
                ->assertStatus(500);

            expect($session->refresh()->received_chunk_indices)->toBe([])
                ->and($disk->get($session->chunksDirectory().'0.part'))->toBe('earlier copy');
            Exceptions::assertReported(
                fn (UploadStorageException $e) => $e->getMessage() === 'Could not write an upload chunk'
                    && $e->context() === ['upload_id' => $session->id, 'chunk_index' => 0],
            );
        });

        it('keeps the session and chunk out of a storage error message', function () {
            Storage::fake('local');
            Exceptions::fake();
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'photo.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => 1000,
                'total_chunks' => 2,
                'received_chunks' => 1,
                // Recorded, but its file is gone.
                'received_chunk_indices' => [0],
            ]);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session->id), [
                    'chunk_index' => 1,
                    'chunk' => UploadedFile::fake()->createWithContent('chunk', 'second'),
                ])
                ->assertStatus(500);

            Exceptions::assertReported(fn (UploadStorageException $e) => str_contains($e->getMessage(), 'Failed to open stream')
                && ! str_contains($e->getMessage(), $session->id)
                && ! str_contains($e->getMessage(), '0.part')
                && $e->context()['upload_id'] === $session->id);
            expect(Storage::disk('local')->allFiles('uploads/'.now()->format('Y/m')))->toBe([]);
        });

        it('lets a retry of the last chunk finish an assembly that failed', function (string $failure) {
            Storage::fake('local');
            Exceptions::fake();
            $disk = Storage::disk('local');
            $user = User::factory()->create();
            $jpeg = UploadedFile::fake()->image('photo.jpg', 40, 40)->getContent();
            [$first, $second] = str_split($jpeg, (int) ceil(strlen($jpeg) / 2));
            $session = createChunkSession($user, totalSize: strlen($jpeg), totalChunks: 2);
            $send = fn (int $index, string $bytes): TestResponse => $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session->id), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', $bytes),
                    'chunk_index' => $index,
                ]);

            $send(0, $first)->assertSuccessful();

            if ($failure === 'a part that cannot be read') {
                chmod($disk->path($session->chunksDirectory().'0.part'), 0);
            } elseif ($failure === 'a name that cannot be given') {
                $this->freezeTime();
                Str::createUuidsUsing(fn () => Uuid::fromString('0190a1b2-0000-4000-8000-000000000000'));
                $disk->makeDirectory('uploads/'.now()->format('Y/m').'/0190a1b2-0000-4000-8000-000000000000.jpg/in-the-way');
            } else {
                DB::unprepared("CREATE TRIGGER refused BEFORE UPDATE OF completed_at ON upload_sessions BEGIN SELECT RAISE(ABORT, 'refused'); END");
            }

            $send(1, $second)->assertStatus(500);

            // The chunk is not recorded, and nothing but parts is stored.
            expect($session->refresh()->received_chunk_indices)->toBe([0])
                ->and($session->received_chunks)->toBe(1)
                ->and($session->completed_at)->toBeNull()
                ->and($disk->allFiles())->each->toStartWith($session->chunksDirectory())
                ->and($disk->exists($session->chunksDirectory().'1.part'))->toBeTrue();

            if ($failure === 'a part that cannot be read') {
                chmod($disk->path($session->chunksDirectory().'0.part'), 0644);
            } elseif ($failure === 'a name that cannot be given') {
                Str::createUuidsNormally();
            } elseif ($failure === 'a row that cannot be updated') {
                DB::unprepared('DROP TRIGGER refused');
            }

            $send(1, $second)->assertSuccessful()->assertJson(['received' => 2, 'complete' => true]);

            $session->refresh();
            expect($disk->get($session->path))->toBe($jpeg)
                ->and($disk->allFiles())->toBe([$session->path]);
        })->with([
            'a part that cannot be read',
            'a name that cannot be given',
            'a row that cannot be updated',
        ]);

        it('names no size in the error of an assembled file of the wrong size', function () {
            Storage::fake('local');
            Exceptions::fake();
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 10, totalChunks: 1);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session->id), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'abcd'),
                    'chunk_index' => 0,
                ])
                ->assertStatus(500);

            Exceptions::assertReported(
                fn (UploadStorageException $e) => $e->getMessage() === 'Assembled file size mismatch'
                    && $e->context() === ['upload_id' => $session->id, 'expected' => 10, 'got' => 4],
            );
        });

        it('answers a resend of a short set without assembling it again', function () {
            Storage::fake('local');
            Exceptions::fake();
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 10, totalChunks: 2);
            $send = fn (int $index, string $bytes): TestResponse => $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session->id), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', $bytes),
                    'chunk_index' => $index,
                ]);

            $send(0, 'abcd')->assertSuccessful();
            $send(1, 'efgh')->assertStatus(500);
            // Taking the index back would let an empty chunk assemble the file again and again.
            $send(1, '')->assertStatus(409);

            Exceptions::assertReportedCount(1);
            expect($session->refresh()->received_chunk_indices)->toBe([0, 1])
                ->and(Storage::disk('local')->allFiles())->each->toStartWith($session->chunksDirectory());
        });

        it('answers a resend of a file the type detector fails on without assembling it again', function () {
            Storage::fake('local');
            Exceptions::fake();
            $user = User::factory()->create();
            // Empty ID3 tags, more than finfo follows.
            $tags = str_repeat("ID3\x03\x00\x00\x00\x00\x00\x00", 60);
            $session = createChunkSession($user, totalSize: strlen($tags), totalChunks: 2);
            $send = fn (int $index, string $bytes): TestResponse => $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session->id), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', $bytes),
                    'chunk_index' => $index,
                ]);

            $send(0, substr($tags, 0, -1))->assertSuccessful();
            $send(1, substr($tags, -1))->assertStatus(500);
            $send(1, substr($tags, -1))->assertStatus(409);

            Exceptions::assertReportedCount(1);
            Exceptions::assertReported(fn (UploadStorageException $e) => str_contains($e->getMessage(), 'indirect count'));
            expect($session->refresh()->received_chunk_indices)->toBe([0, 1])
                ->and(Storage::disk('local')->allFiles())->each->toStartWith($session->chunksDirectory());
        });

        it('reports the error of an assembly whose chunk cannot be taken back', function () {
            Storage::fake('local');
            Exceptions::fake();
            $user = User::factory()->create();
            $jpeg = UploadedFile::fake()->image('photo.jpg', 40, 40)->getContent();
            $session = createChunkSession($user, totalSize: strlen($jpeg), totalChunks: 1);
            DB::unprepared("CREATE TRIGGER stuck BEFORE UPDATE OF completed_at ON upload_sessions BEGIN SELECT RAISE(ABORT, 'no completion'); END");
            DB::unprepared("CREATE TRIGGER refused BEFORE UPDATE ON upload_sessions WHEN NEW.received_chunks < OLD.received_chunks BEGIN SELECT RAISE(ABORT, 'refused'); END");

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session->id), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', $jpeg),
                    'chunk_index' => 0,
                ])
                ->assertStatus(500);

            Exceptions::assertReportedCount(1);
            Exceptions::assertReported(fn (QueryException $e) => str_contains($e->getMessage(), 'no completion'));
            expect($session->refresh()->received_chunk_indices)->toBe([0]);
        });

        it('rejects chunks for another user session', function () {
            Storage::fake('local');
            $owner = User::factory()->create();
            $other = User::factory()->create();

            $session = UploadSession::create([
                'user_id' => $owner->id,
                'original_filename' => 'video.mp4',
                'mime_type' => 'video/mp4',
                'total_size' => 4000000,
                'total_chunks' => 2,
            ]);

            $chunk = UploadedFile::fake()->create('chunk.bin', 2000);

            $this->actingAs($other)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk,
                    'chunk_index' => 0,
                ])
                ->assertForbidden();
        });

        it('rejects chunk index out of range', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'video.mp4',
                'mime_type' => 'video/mp4',
                'total_size' => 4000000,
                'total_chunks' => 2,
            ]);

            $chunk = UploadedFile::fake()->create('chunk.bin', 2000);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk,
                    'chunk_index' => 5,
                ])
                ->assertUnprocessable()
                ->assertJsonValidationErrors('chunk_index');
        });

        it('rejects chunks for already completed sessions', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'photo.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => 1000,
                'total_chunks' => 1,
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/test.jpg',
            ]);

            $chunk = UploadedFile::fake()->create('chunk.bin', 1);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => $chunk,
                    'chunk_index' => 0,
                ])
                ->assertStatus(409);
        });

        it('rejects a chunk that would take the stored parts past the declared size', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 10, totalChunks: 2);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'aaaaaa'),
                    'chunk_index' => 0,
                ])
                ->assertSuccessful();

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'bbbbbb'),
                    'chunk_index' => 1,
                ])
                ->assertUnprocessable()
                ->assertExactJson([
                    'message' => 'The uploaded chunks exceed the file\'s size.',
                    'errors' => ['chunk' => ['The uploaded chunks exceed the file\'s size.']],
                ]);

            expect($session->refresh()->received_chunks)->toBe(1)
                ->and(Storage::disk('local')->allFiles())->toBe([$session->chunksDirectory().'0.part']);
        });

        it('replaces a retried first chunk instead of counting its bytes twice', function () {
            Storage::fake('local');
            $user = User::factory()->create();

            $jpeg = UploadedFile::fake()->image('photo.jpg', 40, 40)->getContent();
            $cut = intdiv(strlen($jpeg) * 2, 3);
            $firstPart = substr($jpeg, 0, $cut);
            $secondPart = substr($jpeg, $cut);
            $session = createChunkSession($user, totalSize: strlen($jpeg), totalChunks: 2);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', str_repeat('x', strlen($firstPart))),
                    'chunk_index' => 0,
                ])
                ->assertSuccessful()
                ->assertJson(['received' => 1, 'complete' => false]);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', $firstPart),
                    'chunk_index' => 0,
                ])
                ->assertSuccessful()
                ->assertJson(['received' => 1, 'complete' => false]);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', $secondPart),
                    'chunk_index' => 1,
                ])
                ->assertSuccessful()
                ->assertJson(['received' => 2, 'complete' => true]);

            $session->refresh();
            expect(Storage::disk('local')->get($session->path))->toBe($jpeg)
                ->and(Storage::disk('local')->allFiles())->toBe([$session->path]);
        });

        it('counts a part another request stored but has not recorded yet', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 10, totalChunks: 2);
            Storage::disk('local')->put($session->chunksDirectory().'0.part', 'aaaaaa');

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'bbbbbb'),
                    'chunk_index' => 1,
                ])
                ->assertUnprocessable()
                ->assertJsonValidationErrors(['chunk' => 'The uploaded chunks exceed the file\'s size.']);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'bbbb'),
                    'chunk_index' => 1,
                ])
                ->assertSuccessful()
                ->assertJson(['received' => 1, 'complete' => false]);
        });

        it('treats a signed chunk index as the same index', function (string $index, int $sameAs) {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 12, totalChunks: 2);

            foreach ([(string) $sameAs, $index] as $sentIndex) {
                $this->actingAs($user)
                    ->post(route('uploads.chunk', $session), [
                        'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'aaaaaa'),
                        'chunk_index' => $sentIndex,
                    ], ['Accept' => 'application/json'])
                    ->assertSuccessful()
                    ->assertJson(['received' => 1, 'complete' => false]);
            }

            expect($session->refresh()->received_chunk_indices)->toBe([$sameAs])
                ->and(Storage::disk('local')->allFiles())->toBe([$session->chunksDirectory().$sameAs.'.part']);
        })->with([
            'a plus sign' => ['+1', 1],
            'a leading space' => [' 1', 1],
            'a trailing space' => ['1 ', 1],
            'a leading newline' => ["\n1", 1],
            'a negative zero' => ['-0', 0],
        ]);

        it('reads chunk indices stored as strings as the same integers', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 12, totalChunks: 3, attributes: [
                'received_chunks' => 1,
                'received_chunk_indices' => ['0'],
            ]);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'aaaa'),
                    'chunk_index' => 0,
                ])
                ->assertSuccessful()
                ->assertJson(['received' => 1, 'complete' => false]);

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'bbbb'),
                    'chunk_index' => 1,
                ])
                ->assertSuccessful()
                ->assertJson(['received' => 2, 'complete' => false]);

            expect($session->refresh()->received_chunk_indices)->toBe([0, 1]);
        });

        it('answers a 409 when another request completes the set while the chunk waits for its lock', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 12, totalChunks: 2);

            $completed = false;
            UploadSession::retrieved(function (UploadSession $retrieved) use (&$completed): void {
                if (! $completed) {
                    $completed = true;
                    UploadSession::whereKey($retrieved->id)->update([
                        'received_chunks' => 2,
                        'received_chunk_indices' => json_encode([0, 1]),
                    ]);
                }
            });

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'aaaaaa'),
                    'chunk_index' => 0,
                ])
                ->assertStatus(409)
                ->assertExactJson(['error' => 'Upload already complete.']);

            expect($completed)->toBeTrue()
                ->and(Storage::disk('local')->allFiles())->toBe([]);
        });

        it('stores and records nothing when another request holds the session lock', function () {
            config(['app.debug' => false]);
            Storage::fake('local');
            Sleep::fake(syncWithCarbon: true);
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 12, totalChunks: 2);
            $heldLock = Cache::store('file')->lock('upload:'.$session->id, 60);
            expect($heldLock->get())->toBeTrue();

            try {
                $this->actingAs($user)
                    ->postJson(route('uploads.chunk', $session), [
                        'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'aaaaaa'),
                        'chunk_index' => 0,
                    ])
                    ->assertServerError();
            } finally {
                $heldLock->release();
            }

            expect($session->refresh()->received_chunk_indices)->toBe([])
                ->and(Storage::disk('local')->allFiles())->toBe([]);
        });

        it('answers a 404 naming no id when the session is deleted while the chunk waits for its lock', function () {
            config(['app.debug' => false]);
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 12, totalChunks: 2);

            $deleted = false;
            UploadSession::retrieved(function (UploadSession $retrieved) use (&$deleted): void {
                if (! $deleted) {
                    $deleted = true;
                    UploadSession::whereKey($retrieved->id)->delete();
                }
            });

            $this->actingAs($user)
                ->postJson(route('uploads.chunk', $session), [
                    'chunk' => UploadedFile::fake()->createWithContent('chunk.bin', 'aaaaaa'),
                    'chunk_index' => 0,
                ])
                ->assertNotFound()
                ->assertExactJson(['message' => 'No query results for model [App\\Models\\UploadSession].']);

            expect($deleted)->toBeTrue()
                ->and(Storage::disk('local')->allFiles())->toBe([]);
        });
    });

    describe('cancel', function () {
        it('deletes chunks and session on cancel', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'video.mp4',
                'mime_type' => 'video/mp4',
                'total_size' => 4000000,
                'total_chunks' => 2,
            ]);

            Storage::disk('local')->makeDirectory($session->chunksDirectory());
            Storage::disk('local')->put($session->chunksDirectory().'0.part', 'data');

            $this->actingAs($user)
                ->deleteJson(route('uploads.cancel', $session))
                ->assertNoContent();

            expect(UploadSession::find($session->id))->toBeNull();
            Storage::disk('local')->assertMissing($session->chunksDirectory().'0.part');
        });

        it('rejects cancellation of another user session', function () {
            $owner = User::factory()->create();
            $other = User::factory()->create();

            $session = UploadSession::create([
                'user_id' => $owner->id,
                'original_filename' => 'video.mp4',
                'mime_type' => 'video/mp4',
                'total_size' => 4000000,
                'total_chunks' => 2,
            ]);

            $this->actingAs($other)
                ->deleteJson(route('uploads.cancel', $session))
                ->assertForbidden();

            expect(UploadSession::find($session->id))->not->toBeNull();
        });

        it('leaves the session and its chunks when another request holds the session lock', function () {
            config(['app.debug' => false]);
            Storage::fake('local');
            Sleep::fake(syncWithCarbon: true);
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 12, totalChunks: 2);
            Storage::disk('local')->put($session->chunksDirectory().'0.part', 'part');
            $heldLock = Cache::store('file')->lock('upload:'.$session->id, 60);
            expect($heldLock->get())->toBeTrue();

            try {
                $this->actingAs($user)
                    ->deleteJson(route('uploads.cancel', $session))
                    ->assertServerError();
            } finally {
                $heldLock->release();
            }

            expect(UploadSession::find($session->id))->not->toBeNull();
            Storage::disk('local')->assertExists($session->chunksDirectory().'0.part');
        });

        it('keeps the file of a session attached before claims deleted the row', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 14, totalChunks: 1, attributes: [
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/attached.jpg',
            ]);
            Storage::disk('local')->put('uploads/2026/03/attached.jpg', 'assembled file');
            Media::factory()->image()->create(['path' => 'uploads/2026/03/attached.jpg']);

            $this->actingAs($user)
                ->deleteJson(route('uploads.cancel', $session))
                ->assertNoContent();

            expect(UploadSession::find($session->id))->toBeNull();
            Storage::disk('local')->assertExists('uploads/2026/03/attached.jpg');
        });

        it('removes nothing when an attach took the session while the cancel waited', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $staleSession = createChunkSession($user, totalSize: 14, totalChunks: 1, attributes: [
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/claimed.jpg',
            ]);
            Storage::disk('local')->put('uploads/2026/03/claimed.jpg', 'assembled file');
            Storage::disk('local')->put($staleSession->chunksDirectory().'0.part', 'part');

            UploadSession::whereKey($staleSession->id)->delete();
            Media::factory()->image()->create(['path' => 'uploads/2026/03/claimed.jpg']);

            $thrown = null;
            try {
                app(UploadController::class)->cancel(CancelUploadRequest::create('/', 'DELETE'), $staleSession, app(UploadCleanupService::class));
            } catch (ModelNotFoundException $exception) {
                $thrown = $exception;
            }

            expect($thrown?->getModel())->toBe(UploadSession::class)
                ->and($thrown?->getIds())->toBe([]);
            Storage::disk('local')->assertExists('uploads/2026/03/claimed.jpg');
            Storage::disk('local')->assertExists($staleSession->chunksDirectory().'0.part');
        });
    });

    describe('memory store integration', function () {
        it('creates a memory with pre-uploaded files via upload IDs', function () {
            Storage::fake('local');
            $user = User::factory()->create();

            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'beach.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => 5000,
                'total_chunks' => 1,
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/test-uuid.jpg',
            ]);

            Storage::disk('local')->put('uploads/2026/03/test-uuid.jpg', 'fake image data');

            $this->actingAs($user)
                ->post(route('memories.store'), [
                    'title' => 'Chunked upload memory',
                    'memory_date' => '2026-03-13',
                    'uploads' => [$session->id],
                ])
                ->assertRedirect('/');

            $memory = Memory::first();
            expect($memory->media)->toHaveCount(1);

            $media = $memory->media->first();
            expect($media->original_filename)->toBe('beach.jpg')
                ->and($media->mime_type)->toBe('image/jpeg')
                ->and($media->path)->toBe('uploads/2026/03/test-uuid.jpg')
                ->and($media->order)->toBe(0);
        });

        it('rejects upload IDs belonging to another user', function () {
            $owner = User::factory()->create();
            $other = User::factory()->create();

            $session = UploadSession::create([
                'user_id' => $owner->id,
                'original_filename' => 'beach.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => 5000,
                'total_chunks' => 1,
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/test.jpg',
            ]);

            $this->actingAs($other)
                ->post(route('memories.store'), [
                    'title' => 'Stolen upload',
                    'memory_date' => '2026-03-13',
                    'uploads' => [$session->id],
                ])
                ->assertNotFound();
        });

        it('rejects incomplete upload IDs', function () {
            $user = User::factory()->create();

            $session = UploadSession::create([
                'user_id' => $user->id,
                'original_filename' => 'beach.jpg',
                'mime_type' => 'image/jpeg',
                'total_size' => 5000,
                'total_chunks' => 2,
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
            ]);

            $this->actingAs($user)
                ->post(route('memories.store'), [
                    'title' => 'Incomplete upload',
                    'memory_date' => '2026-03-13',
                    'uploads' => [$session->id],
                ])
                ->assertNotFound();
        });

        it('deletes the upload session when the memory takes its file', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 14, totalChunks: 1, attributes: [
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/taken.jpg',
            ]);
            Storage::disk('local')->put('uploads/2026/03/taken.jpg', 'assembled file');

            $this->actingAs($user)
                ->post(route('memories.store'), [
                    'title' => 'Claimed upload',
                    'memory_date' => '2026-03-13',
                    'uploads' => [$session->id],
                ])
                ->assertRedirect('/');

            expect(UploadSession::find($session->id))->toBeNull()
                ->and(Media::sole()->path)->toBe('uploads/2026/03/taken.jpg');
            Storage::disk('local')->assertExists('uploads/2026/03/taken.jpg');
        });

        it('rejects attaching the same upload to a second memory', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 14, totalChunks: 1, attributes: [
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/once.jpg',
            ]);
            Storage::disk('local')->put('uploads/2026/03/once.jpg', 'assembled file');

            $this->actingAs($user)
                ->post(route('memories.store'), [
                    'title' => 'First memory',
                    'memory_date' => '2026-03-13',
                    'uploads' => [$session->id],
                ])
                ->assertRedirect('/');

            $this->actingAs($user)
                ->post(route('memories.store'), [
                    'title' => 'Second memory',
                    'memory_date' => '2026-03-13',
                    'uploads' => [$session->id],
                ])
                ->assertNotFound();

            expect(Memory::count())->toBe(1)
                ->and(Media::count())->toBe(1);
        });

        it('answers 404 to a cancel after the upload was attached and keeps the file', function () {
            Storage::fake('local');
            $user = User::factory()->create();
            $session = createChunkSession($user, totalSize: 14, totalChunks: 1, attributes: [
                'received_chunks' => 1,
                'received_chunk_indices' => [0],
                'completed_at' => now(),
                'path' => 'uploads/2026/03/kept.jpg',
            ]);
            Storage::disk('local')->put('uploads/2026/03/kept.jpg', 'assembled file');

            $this->actingAs($user)
                ->post(route('memories.store'), [
                    'title' => 'Attached upload',
                    'memory_date' => '2026-03-13',
                    'uploads' => [$session->id],
                ])
                ->assertRedirect('/');

            $this->actingAs($user)
                ->deleteJson(route('uploads.cancel', $session->id))
                ->assertNotFound();

            Storage::disk('local')->assertExists('uploads/2026/03/kept.jpg');
        });
    });
});
