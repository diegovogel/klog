<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Factories\HasFactory;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsToMany;
use Illuminate\Database\Eloquent\SoftDeletes;
use Illuminate\Support\Str;

class Tag extends Model
{
    use HasFactory, SoftDeletes;

    protected $fillable = [
        'name',
        'slug',
    ];

    public function memories(): BelongsToMany
    {
        return $this->belongsToMany(Memory::class)->withTimestamps();
    }

    // Auto-generate slug when creating
    protected static function booted(): void
    {
        static::creating(function ($tag) {
            if (empty($tag->slug)) {
                $tag->slug = Str::slug($tag->name);
            }
        });
    }

    /**
     * Find a tag by the slug of the given name, trashed rows included, or create it.
     *
     * A trashed tag is restored, and every live memory already pivoted to it is
     * reindexed: SearchIndexer leaves trashed tags out of `tag_names`, so a memory
     * reindexed while the tag was trashed would otherwise stay unsearchable by it.
     * No transaction is opened here, so the restore and the reindex join the
     * caller's transaction when there is one.
     */
    public static function findOrCreateByName(string $name): self
    {
        $name = trim($name);
        $slug = Str::slug($name);

        $tag = static::withTrashed()->where('slug', $slug)->first();

        if ($tag) {
            if ($tag->trashed()) {
                $tag->restore();
                $tag->memories()->each(fn (Memory $memory) => $memory->reindexSearch());
            }

            return $tag;
        }

        return static::create(['name' => $name]);
    }
}
