<?php

use App\Models\WebClipping;

function stripWebClippingAttributes(): void
{
    $migration = require database_path('migrations/2026_12_14_234722_strip_attributes_from_web_clipping_content.php');
    $migration->up();
}

it('strips attributes from stored clipping content, soft-deleted rows included', function () {
    $clipping = WebClipping::factory()->create(['content' => '<p onclick=alert(1)>Text</p>']);
    $deleted = WebClipping::factory()->create(['content' => '<h1 autofocus onfocus="alert(1)">Title</h1>']);
    $deleted->delete();

    stripWebClippingAttributes();

    expect($clipping->fresh()->content)->toBe('<p>Text</p>')
        ->and(WebClipping::withTrashed()->find($deleted->id)->content)->toBe('<h1>Title</h1>');
});

it('leaves clean and empty clipping content alone', function () {
    $clean = WebClipping::factory()->create(['content' => "<p>5 < 6 & 7 > 2</p>\n<br/>"]);
    $empty = WebClipping::factory()->create(['content' => null]);

    stripWebClippingAttributes();

    expect($clean->fresh()->content)->toBe("<p>5 < 6 & 7 > 2</p>\n<br/>")
        ->and($empty->fresh()->content)->toBeNull();
});
