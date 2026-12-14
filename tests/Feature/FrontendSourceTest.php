<?php

use Illuminate\Support\Facades\File;
use Symfony\Component\Finder\SplFileInfo;

/**
 * The front-end files are served as they are, with no bundler to resolve or
 * rewrite anything. These checks catch what a bundler used to catch.
 */

/**
 * @return array<int, SplFileInfo>
 */
function frontendFiles(string $directory, string $extension): array
{
    return array_values(array_filter(
        File::allFiles(resource_path($directory)),
        fn (SplFileInfo $file): bool => $file->getExtension() === $extension,
    ));
}

/**
 * The module specifiers a script loads: static imports (bindings may span
 * several lines), re-exports and import() calls, wherever they are on a line.
 *
 * @return array<int, string>
 */
function importSpecifiers(string $source): array
{
    $bindings = '[\w$*{},\s]+?';
    $specifier = '([\'"`])([^\'"`\n]+)\1';

    $patterns = [
        '/(?<![\w$.])import(?![\w$])\s*(?:'.$bindings.'\s*from\s*)?'.$specifier.'/',
        '/(?<![\w$.])export(?![\w$])\s*'.$bindings.'\s*from\s*'.$specifier.'/',
        '/(?<![\w$.])import\s*\(\s*'.$specifier.'/',
    ];

    $found = [];

    foreach ($patterns as $pattern) {
        preg_match_all($pattern, $source, $matches, PREG_SET_ORDER | PREG_OFFSET_CAPTURE);

        foreach ($matches as $match) {
            $found[$match[2][1]] = $match[2][0];
        }
    }

    ksort($found);

    return array_values($found);
}

describe('script imports', function () {
    it('finds every form of import', function (string $source, array $expected) {
        expect(importSpecifiers($source))->toBe($expected);
    })->with([
        'side-effect import' => ["import './a.js'", ['./a.js']],
        'named import' => ["import { post, del } from './http.js'", ['./http.js']],
        'default and namespace imports' => ["import a from \"./a.js\"\nimport * as b from './b.js'", ['./a.js', './b.js']],
        'import over several lines' => ["import {\n    post,\n    del,\n} from './http'\n", ['./http']],
        'import without spaces' => ["import{a}from'./a.js';import'./b.js'", ['./a.js', './b.js']],
        'import after another statement' => ["const x = 1; import './late'", ['./late']],
        're-exports' => ["export * from './a.js'\nexport {\n    b,\n} from './b.js'", ['./a.js', './b.js']],
        'import() call' => ["const a = await import('./a.js')\nimport(\n    \"./b.js\"\n)", ['./a.js', './b.js']],
        'import() call with a template literal' => ['import(`./components/tag-input`)', ['./components/tag-input']],
        'bare specifier' => ["import axios from 'axios'", ['axios']],
        'no imports' => ["export const important = 'import'\nexport function get (url) { return fetch(url) }\nconst text = \"imports nothing from here\"", []],
    ]);

    it('uses relative specifiers that end in .js and point at a file', function () {
        $checked = 0;

        foreach (frontendFiles('js', 'js') as $file) {
            foreach (importSpecifiers($file->getContents()) as $specifier) {
                $label = $file->getRelativePathname().' imports '.$specifier;

                expect(str_starts_with($specifier, './') || str_starts_with($specifier, '../'))->toBeTrue($label.' (not relative)')
                    ->and(str_ends_with($specifier, '.js'))->toBeTrue($label.' (no .js extension)')
                    ->and(is_file($file->getPath().'/'.$specifier))->toBeTrue($label.' (file not found)');

                $checked++;
            }
        }

        expect($checked)->toBeGreaterThanOrEqual(14);
    });

    it('imports every component from the entry script', function () {
        $entry = File::get(resource_path('js/app.js'));

        foreach (File::files(resource_path('js/components')) as $component) {
            expect($entry)->toContain("import './components/".$component->getFilename()."'");
        }
    });
});

describe('stylesheet imports', function () {
    it('points every @import at a file', function () {
        $checked = 0;

        foreach (frontendFiles('css', 'css') as $file) {
            preg_match_all('/@import\s+(?:url\(\s*)?[\'"]?([^\'"\s);]+)/', $file->getContents(), $matches);

            foreach ($matches[1] as $target) {
                expect(is_file($file->getPath().'/'.$target))
                    ->toBeTrue($file->getRelativePathname().' imports '.$target.' (file not found)');

                $checked++;
            }
        }

        expect($checked)->toBeGreaterThanOrEqual(17);
    });

    it('imports every stylesheet from the entry stylesheet', function () {
        $entry = File::get(resource_path('css/app.css'));

        foreach (frontendFiles('css', 'css') as $file) {
            if ($file->getRelativePathname() === 'app.css') {
                continue;
            }

            expect($entry)->toContain('@import "'.$file->getRelativePathname().'";');
        }
    });
});

describe('vendor prefixes', function () {
    it('writes the -webkit- twin above every property Safari still needs it for', function () {
        $checked = 0;

        foreach (frontendFiles('css', 'css') as $file) {
            if ($file->getRelativePathname() === 'pico.min.css') {
                continue;
            }

            $css = $file->getContents();

            preg_match_all('/(?<![\w-])(user-select|backdrop-filter)\s*:\s*([^;}]+);/', $css, $matches, PREG_SET_ORDER | PREG_OFFSET_CAPTURE);

            foreach ($matches as $match) {
                $twin = '-webkit-'.$match[1][0].': '.trim($match[2][0]).';';

                expect(str_ends_with(rtrim(substr($css, 0, $match[0][1])), $twin))
                    ->toBeTrue($file->getRelativePathname().' needs "'.$twin.'" on the line above "'.$match[0][0].'"');

                $checked++;
            }
        }

        expect($checked)->toBeGreaterThanOrEqual(5);
    });
});

describe('removed build tooling', function () {
    it('leaves no mention of axios or vite in the front end', function () {
        $files = [
            ...array_map(fn (SplFileInfo $file): string => $file->getPathname(), File::allFiles(resource_path())),
            base_path('package.json'),
            base_path('package-lock.json'),
        ];

        foreach ($files as $file) {
            expect(preg_match('/\b(axios|vite)\b/i', File::get($file)))
                ->toBe(0, str_replace(base_path().'/', '', $file).' mentions axios or vite');
        }

        expect(count($files))->toBeGreaterThan(40);
    });

    it('has no vite config', function () {
        expect(file_exists(base_path('vite.config.js')))->toBeFalse();
    });
});

describe('service worker', function () {
    it('caches the versioned asset path and not the old build path', function () {
        $worker = File::get(public_path('sw.js'));

        expect($worker)->toContain("url.pathname.startsWith('/assets/')")
            ->not->toContain('/build/');
    });

    it('no longer uses the cache name from the build era, so that cache is dropped', function () {
        expect(File::get(public_path('sw.js')))->toMatch("/^const CACHE_NAME = 'klog-v\d+'$/m")
            ->not->toContain("'klog-v1'");
    });
});
