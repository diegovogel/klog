<?php

use App\Services\AssetManifest;
use Illuminate\Support\Facades\File;

beforeEach(function () {
    $this->root = sys_get_temp_dir().'/klog-asset-manifest-'.bin2hex(random_bytes(8));

    File::ensureDirectoryExists($this->root.'/css/components');
    File::ensureDirectoryExists($this->root.'/js/lib');

    File::put($this->root.'/css/app.css', '@import "components/card.css";');
    File::put($this->root.'/css/components/card.css', '.card { color: red; }');
    File::put($this->root.'/js/app.js', "import './lib/http.js'");
    File::put($this->root.'/js/lib/http.js', 'export const answer = 42');
    File::put($this->root.'/secret.txt', 'outside the asset folders');

    $this->manifest = fn (): AssetManifest => new AssetManifest([
        'css' => $this->root.'/css',
        'js' => $this->root.'/js',
    ]);
});

afterEach(function () {
    File::deleteDirectory($this->root);
});

describe('asset version', function () {
    it('is 16 lowercase hex characters', function () {
        expect(($this->manifest)()->version())->toMatch('/^[0-9a-f]{16}$/');
    });

    it('is stable between calls and between instances', function () {
        $manifest = ($this->manifest)();

        expect($manifest->version())->toBe($manifest->version())
            ->and(($this->manifest)()->version())->toBe($manifest->version());
    });

    it('hashes each path and its contents in byte order of the paths', function () {
        $expected = hash('sha256', implode('', [
            "css/app.css\0".'@import "components/card.css";'."\0",
            "css/components/card.css\0".'.card { color: red; }'."\0",
            "js/app.js\0"."import './lib/http.js'"."\0",
            "js/lib/http.js\0".'export const answer = 42'."\0",
        ]));

        expect(($this->manifest)()->version())->toBe(substr($expected, 0, 16));
    });

    it('changes when the content of a file changes', function (string $file) {
        $before = ($this->manifest)()->version();

        File::append($this->root.'/'.$file, "\n/* changed */");

        expect(($this->manifest)()->version())->not->toBe($before);
    })->with([
        'entry stylesheet' => 'css/app.css',
        'nested stylesheet' => 'css/components/card.css',
        'entry script' => 'js/app.js',
        'nested script' => 'js/lib/http.js',
    ]);

    it('changes when a file is added or renamed', function () {
        $before = ($this->manifest)()->version();

        File::put($this->root.'/js/lib/extra.js', '');
        $afterAdding = ($this->manifest)()->version();

        File::move($this->root.'/js/lib/extra.js', $this->root.'/js/lib/other.js');
        $afterRenaming = ($this->manifest)()->version();

        expect($afterAdding)->not->toBe($before)
            ->and($afterRenaming)->not->toBe($afterAdding)
            ->and($afterRenaming)->not->toBe($before);
    });

    it('ignores files that are not stylesheets or scripts', function () {
        $before = ($this->manifest)()->version();

        File::put($this->root.'/css/notes.txt', 'not an asset');
        File::put($this->root.'/js/helper.php', '<?php echo 1;');
        File::put($this->root.'/js/view.blade.php', '<p></p>');
        File::put($this->root.'/js/app.js.map', '{}');

        $manifest = ($this->manifest)();

        expect($manifest->version())->toBe($before)
            ->and(array_keys($manifest->files()))->toBe([
                'css/app.css',
                'css/components/card.css',
                'js/app.js',
                'js/lib/http.js',
            ]);
    });
});

describe('asset lookup', function () {
    it('resolves a scanned file to its place on disk', function () {
        $manifest = ($this->manifest)();

        expect($manifest->path('css/components/card.css'))->toBe($this->root.'/css/components/card.css')
            ->and($manifest->contentType('css/components/card.css'))->toBe('text/css; charset=utf-8')
            ->and($manifest->path('js/lib/http.js'))->toBe($this->root.'/js/lib/http.js')
            ->and($manifest->contentType('js/lib/http.js'))->toBe('text/javascript; charset=utf-8');
    });

    it('resolves nothing that is not in the scanned list', function (string $path) {
        expect(($this->manifest)()->path($path))->toBeNull();
    })->with([
        'missing file' => 'css/missing.css',
        'file outside the folders' => 'secret.txt',
        'parent folder' => '../secret.txt',
        'parent folder from an asset folder' => 'css/../secret.txt',
        'existing asset through a parent folder' => 'css/../css/app.css',
        'leading slash' => '/css/app.css',
        'backslashes' => 'css\\..\\secret.txt',
        'backslash as the separator' => 'css\\app.css',
        'folder' => 'css',
        'empty path' => '',
    ]);

    it('lists the real entry points of the app', function () {
        expect(app(AssetManifest::class)->files())
            ->toHaveKey('css/app.css', resource_path('css/app.css'))
            ->toHaveKey('js/app.js', resource_path('js/app.js'));
    });

    it('is shared as a singleton', function () {
        expect(app(AssetManifest::class))->toBe(app(AssetManifest::class));
    });
});
