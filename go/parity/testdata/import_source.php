<?php

// Builds the Laravel data the import comparison (../import_test.go) imports, with
// the app's own models and services: every case architecture 14 and plan 5 name,
// and the rows that are awkward to copy or to show. The harness runs it with one
// PHP instance's environment, and it refuses to write anywhere else.
//
// php import_source.php REPO INSTANCE_FOLDER MEDIA_FIXTURES_FOLDER

use App\Enums\UserRole;
use App\Models\AppSetting;
use App\Models\Child;
use App\Models\Memory;
use App\Models\Tag;
use App\Models\User;
use App\Services\HtmlSanitizer;
use App\Services\MediaStorageService;
use App\Services\TwoFactorService;
use App\Services\UserInviteService;
use Illuminate\Contracts\Console\Kernel;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Storage;

[, $repo, $root, $fixtures] = $argv;

require $repo.'/vendor/autoload.php';
$app = require $repo.'/bootstrap/app.php';
$app->make(Kernel::class)->bootstrap();

foreach ([storage_path(), config('database.connections.sqlite.database'), config('filesystems.disks.local.root')] as $path) {
    if (! str_starts_with($path, $root.'/')) {
        fwrite(STDERR, "refusing to seed: $path is outside $root\n");
        exit(2);
    }
}

const PASSWORD = 'parity-password-1';
const TOTP_SECRET = 'JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP';

$recovery = fn (string $prefix): array => array_map(fn (int $n): string => sprintf('%s-%05d', $prefix, $n), range(1, 8));

$user = function (string $name, string $email, UserRole $role = UserRole::MEMBER, array $more = []): User {
    $user = new User;
    $user->forceFill(['name' => $name, 'email' => $email, 'password' => PASSWORD, 'role' => $role] + $more)->save();

    return $user;
};

$admin = $user('Ada Admin', 'ada@example.test', UserRole::ADMIN);
$member = $user('Ben Member', 'ben@example.test', UserRole::MEMBER, ['remember_token' => 'parity-remember-token', 'email_verified_at' => '2025-03-04 05:06:07']);
$email2fa = $user('Eve Email', 'eve@example.test', UserRole::MEMBER, [
    'two_factor_method' => 'email',
    'two_factor_confirmed_at' => '2025-06-01 10:00:00',
    'two_factor_recovery_codes' => TwoFactorService::hashRecoveryCodes($recovery('EMAIL')),
]);
$authenticator = $user('Ann Authenticator', 'ann@example.test', UserRole::MEMBER, [
    'two_factor_method' => 'authenticator',
    'two_factor_secret' => TOTP_SECRET,
    'two_factor_confirmed_at' => '2025-07-01 10:00:00',
    'two_factor_recovery_codes' => TwoFactorService::hashRecoveryCodes($recovery('TOTPS')),
]);
// A setup started and never confirmed.
$user('Uma Unconfirmed', 'uma@example.test', UserRole::MEMBER, [
    'two_factor_method' => 'authenticator',
    'two_factor_secret' => TOTP_SECRET,
]);
$deactivated = $user('Dana Deactivated', 'dana@example.test');
$odd = $user('Zoë O\'Brien <b>&amp;</b> "Zee"', 'zoe@example.test', UserRole::ADMIN);
// A deleted user: its id is never given out again.
$user('Gone', 'gone@example.test')->delete();

DB::table('two_factor_remembered_devices')->insert([
    'user_id' => $email2fa->id, 'token_hash' => str_repeat('a', 64), 'expires_at' => now()->addDays(20),
    'created_at' => now(), 'updated_at' => now(),
]);

$invites = app(UserInviteService::class);
$pending = $invites->invite(['name' => 'Pat Pending', 'email' => 'pat@example.test', 'role' => UserRole::MEMBER]);
$expired = $invites->invite(['name' => 'Xia Expired', 'email' => 'xia@example.test', 'role' => UserRole::ADMIN]);
$expired->forceFill(['expires_at' => now()->subDays(3)])->save();
$accepted = $invites->invite(['name' => 'Al Accepted', 'email' => 'al@example.test', 'role' => UserRole::MEMBER]);
$invites->accept($accepted, 'Al Accepted', PASSWORD);
// A pending invite of a user who was then deactivated.
$blocked = $invites->invite(['name' => 'Bo Blocked', 'email' => 'bo@example.test', 'role' => UserRole::MEMBER]);
$blocked->user->deactivate();

$sanitizer = app(HtmlSanitizer::class);
$storage = app(MediaStorageService::class);

$memory = function (User $by, ?string $title, ?string $html, string $date, array $tags = [], array $children = []) use ($sanitizer): Memory {
    $memory = Memory::create([
        'user_id' => $by->id,
        'title' => $title,
        'content' => $sanitizer->sanitize($html),
        'memory_date' => $date,
    ]);
    foreach ($tags as $name) {
        $memory->tags()->attach(Tag::findOrCreateByName($name)->id);
    }
    foreach ($children as $name) {
        $memory->children()->attach(Child::findOrCreateByName($name)->id);
    }
    $memory->reindexSearch();

    return $memory;
};

$upload = fn (string $file, string $name, string $mime): UploadedFile => new UploadedFile("$fixtures/$file", $name, $mime, null, true);

// Three feed pages: plain memories first, several sharing a date.
for ($n = 1; $n <= 14; $n++) {
    $memory(
        $n % 3 === 0 ? $member : $admin,
        "Filler $n",
        "<p>Day $n at the allotment, digging potatoes.</p>",
        sprintf('2025-%02d-%02d', 1 + intdiv($n, 6), 1 + intdiv($n, 3)),
        $n % 4 === 0 ? ['garden'] : [],
        $n % 5 === 0 ? ['Mia'] : [],
    );
}

$memory($admin, 'Birthday party', '<h2>Cake</h2><p>Mia turned <strong>four</strong> &amp; blew out the candles.</p><ul><li>Balloons</li><li><em>Presents</em></li></ul>', '2026-02-14', ['birthday', 'family', 'Ünïcode Tag'], ['Mia', 'Theo']);
$memory($member, 'Café in Zürich', '<p>Déjà vu at the café: crème brûlée, straße, İstanbul.</p><p><a href="https://example.com/?a=1&b=2" title="x">a link</a><br>next line</p>', '2026-02-14', ['travel'], ['Theo']);
$memory($odd, 'Quotes "and" <angles> & ampersands', '<blockquote><p>"Washing the dishes," she said. &lt;script&gt;</p></blockquote>', '2026-02-13', ['family']);
$memory($deactivated, null, '<p>A memory with no title, by someone now deactivated.</p>', '2026-02-12');
$memory($admin, str_repeat('A long title that wraps ', 8), null, '2026-02-11');

$photos = $memory($admin, 'Photos', '<p>Three pictures.</p>', '2026-02-10', ['family'], ['Mia']);
$storage->storeForMemory($photos, [
    $upload('photo.jpg', 'IMG 0001 "final".jpg', 'image/jpeg'),
    $upload('photo.png', 'Zürich.png', 'image/png'),
    $upload('anim.gif', 'anim.gif', 'image/gif'),
]);
$sound = $memory($member, 'Sounds', null, '2026-02-09');
$storage->storeForMemory($sound, [$upload('tone.wav', 'tone.wav', 'audio/wav'), $upload('tone.m4a', 'voice memo.m4a', 'audio/mp4')]);
// The MOV is converted by the sync queue, as production converts it.
$video = $memory($admin, 'First steps', '<p>Theo walks.</p>', '2026-02-08', ['birthday'], ['Theo']);
$storage->storeForMemory($video, [$upload('clip.mp4', 'steps.mp4', 'video/mp4'), $upload('clip.mov', 'IMG_2.MOV', 'video/quicktime')]);

// Media that a conversion still has to reach, or gave up on.
$waiting = $memory($admin, 'Waiting for conversion', null, '2026-02-07');
foreach (['pending' => 'pending', 'processing' => 'processing', 'failed' => 'failed'] as $name => $status) {
    Storage::disk('local')->put("uploads/2026/02/$name.mov", file_get_contents("$fixtures/$name.mov"));
    $waiting->media()->create([
        'filename' => $name, 'original_filename' => "$name.MOV", 'mime_type' => 'video/quicktime',
        'size' => filesize("$fixtures/$name.mov"), 'disk' => 'local', 'path' => "uploads/2026/02/$name.mov",
        'type' => 'video', 'order' => 0, 'processing_status' => $status,
    ]);
}
foreach (['pending', 'failed'] as $status) {
    Storage::disk('local')->put("uploads/2026/02/$status-image.jpg", file_get_contents("$fixtures/photo.jpg"));
    $waiting->media()->create([
        'filename' => "$status-image", 'original_filename' => "$status.jpg", 'mime_type' => 'image/jpeg',
        'size' => filesize("$fixtures/photo.jpg"), 'disk' => 'local', 'path' => "uploads/2026/02/$status-image.jpg",
        'type' => 'image', 'order' => 1, 'processing_status' => $status,
    ]);
}

// Web clippings: with and without title, text and screenshot, and a trashed one.
$clips = $memory($member, 'Things to read', '<p>Saved for later.</p>', '2026-02-06');
$full = $clips->webClippings()->create(['url' => 'https://example.com/recipes/pancakes?x=1&y=2']);
$full->forceFill([
    'title' => 'Pancakes & syrup', 'content' => '<h1>Pancakes</h1><p>Flour, milk, eggs &amp; a pinch of salt.</p><ul><li>Whisk</li></ul>',
    'fetch_attempts' => 1, 'screenshot_attempts' => 2,
])->save();
$storage->storeScreenshotForClipping($full, "$fixtures/photo.png");
$clips->webClippings()->create(['url' => 'https://example.org/bare'])->forceFill(['fetch_attempts' => 14, 'screenshot_attempts' => 14])->save();
$clips->webClippings()->create(['url' => 'https://gone.example/dropped'])->delete();
$clips->reindexSearch();

// Stored text the stored-content check refuses: both apps print it escaped.
$raw = $memory($admin, 'Raw row', null, '2026-02-05');
$raw->forceFill(['content' => '<p onclick="go()">typed by hand <b>bold</b></p>'])->save();
$rawClip = $raw->webClippings()->create(['url' => 'https://example.net/raw']);
$rawClip->forceFill(['content' => '<div class="x">an old extractor wrote this</div>'])->save();
$raw->reindexSearch();

// Soft deletes: a memory with all it holds, a picture of a live memory, a tag
// and a child still attached to live memories.
$trashed = $memory($admin, 'Deleted memory', '<p>Gone, with birthday cake.</p>', '2026-02-04', ['birthday'], ['Mia']);
$storage->storeForMemory($trashed, [$upload('photo.jpg', 'deleted.jpg', 'image/jpeg')]);
$trashed->webClippings()->create(['url' => 'https://example.com/deleted']);
$trashed->load('webClippings')->deleteWithRelations();
$kept = $memory($admin, 'One picture removed', null, '2026-02-03', ['old tag', 'family'], ['Old Child', 'Mia']);
$removed = $storage->storeForMemory($kept, [$upload('photo.jpg', 'removed.jpg', 'image/jpeg'), $upload('photo.png', 'kept.png', 'image/png')]);
$removed[0]->delete();
Tag::where('name', 'old tag')->first()->delete();
Child::where('name', 'Old Child')->first()->delete();
$kept->reindexSearch();
// A tag and a child that no memory uses.
Tag::findOrCreateByName('unused');
Child::findOrCreateByName('Nobody yet');

// Dates Go reads differently from PHP, on trashed rows so no page shows them
// (register D63, D70, D69).
$dates = [];
foreach (['null' => null, 'number' => 20260114, 'words' => '15 January 2026'] as $name => $value) {
    $row = $memory($admin, "Odd date: $name", null, '2026-01-01');
    $row->delete();
    DB::table('memories')->where('id', $row->id)->update(['memory_date' => $value]);
    $dates[$name] = $row->id;
}

AppSetting::setValue('maintainer_email', config('klog.maintainer_email'));
AppSetting::setValue('maintainer_email_autodiscovered', 'found@example.test');
AppSetting::setValue('two_factor_remember_days', '45');
AppSetting::setValue('screenshots_enabled', 'false');

$deactivated->deactivate();

echo json_encode([
    'password' => PASSWORD,
    'totp_secret' => TOTP_SECRET,
    'recovery' => ['eve@example.test' => $recovery('EMAIL'), 'ann@example.test' => $recovery('TOTPS')],
    'invites' => [
        'pending' => $pending->token, 'expired' => $expired->token,
        'accepted' => $accepted->token, 'blocked' => $blocked->token,
    ],
    'users' => ['ada' => $admin->id, 'ben' => $member->id, 'eve' => $email2fa->id, 'ann' => $authenticator->id],
    'raw_memory' => $raw->id,
    'raw_clipping' => $rawClip->id,
    'odd_dates' => $dates,
], JSON_THROW_ON_ERROR);
