<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Concerns\HasUuids;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\BelongsTo;

class UploadSession extends Model
{
    use HasUuids;

    protected $fillable = [
        'user_id',
        'original_filename',
        'mime_type',
        'total_size',
        'total_chunks',
        'received_chunks',
        'received_chunk_indices',
        'disk',
        'path',
        'completed_at',
    ];

    protected function casts(): array
    {
        return [
            'total_size' => 'integer',
            'total_chunks' => 'integer',
            'received_chunks' => 'integer',
            'received_chunk_indices' => 'array',
            'completed_at' => 'datetime',
        ];
    }

    /**
     * The finished uploads behind the `uploads[]` ids of a failed save, in the
     * ids' order, so the create form can show them again (register row D147).
     * `missing` says that an id names none of this user's: an upload that is
     * gone, unfinished or another person's, which look the same.
     *
     * @return array{sessions: list<self>, missing: bool}
     */
    public static function finishedFor(int $userId, mixed $ids): array
    {
        $ids = array_unique(array_filter(
            is_array($ids) ? $ids : [],
            fn (mixed $id): bool => is_string($id) && $id !== '',
        ));

        if ($ids === []) {
            return ['sessions' => [], 'missing' => false];
        }

        // Matched here, not in SQL, however many ids the request carried.
        $finished = static::where('user_id', $userId)->whereNotNull('completed_at')->get()->keyBy('id');
        $sessions = array_values(array_filter(array_map(fn (string $id): ?self => $finished->get($id), $ids)));

        return ['sessions' => $sessions, 'missing' => count($sessions) < count($ids)];
    }

    public function user(): BelongsTo
    {
        return $this->belongsTo(User::class);
    }

    public function isComplete(): bool
    {
        return $this->received_chunks === $this->total_chunks;
    }

    public function chunksDirectory(): string
    {
        return 'uploads/chunks/'.$this->id.'/';
    }
}
