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

        // SearchIndexer leaves trashed tags out of `tag_names`, so a memory reindexed
        // while the tag was trashed would stay unsearchable by it (D21)
        static::restored(fn (Tag $tag) => $tag->memories()->each(fn (Memory $memory) => $memory->reindexSearch()));
    }

    /**
     * Find a tag by the slug of the given name, trashed rows included (restored), or create it.
     */
    public static function findOrCreateByName(string $name): self
    {
        $name = trim($name);
        $slug = Str::slug($name);

        $tag = static::withTrashed()->where('slug', $slug)->first();

        if ($tag) {
            if ($tag->trashed()) {
                $tag->restore();
            }

            return $tag;
        }

        return static::create(['name' => $name]);
    }
}
