<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Support\Facades\DB;

return new class extends Migration
{
    /**
     * Content archived before the extractor stripped attributes from encoded
     * tags may hold event handlers. The extractor never keeps attributes on
     * purpose, so removing all of them loses nothing.
     */
    public function up(): void
    {
        DB::table('web_clippings')
            ->whereNotNull('content')
            ->select(['id', 'content'])
            ->chunkById(100, function ($clippings) {
                foreach ($clippings as $clipping) {
                    $clean = preg_replace('/<(\w+)\s[^>]*>/', '<$1>', $clipping->content);

                    if ($clean === null) {
                        throw new RuntimeException("Could not clean web clipping {$clipping->id}: ".preg_last_error_msg());
                    }

                    if ($clean !== $clipping->content) {
                        DB::table('web_clippings')->where('id', $clipping->id)->update(['content' => $clean]);
                    }
                }
            });
    }
};
