<?php

namespace App\Http\Requests;

use App\Enums\MemoryType;
use Carbon\Carbon;
use Illuminate\Contracts\Validation\ValidationRule;
use Illuminate\Foundation\Http\FormRequest;
use Illuminate\Support\Facades\Validator;
use Illuminate\Validation\Rule;

class SearchRequest extends FormRequest
{
    public function authorize(): bool
    {
        return true;
    }

    /**
     * @return array<string, array<int, ValidationRule|string>>
     */
    public function rules(): array
    {
        // Only a day can be compared with `to`. Laravel reads any other `from`
        // with strtotime, so the error on `to` would depend on what that finds.
        $fromIsADay = Validator::make($this->only('from'), ['from' => 'date_format:Y-m-d'])->passes();

        return [
            'q' => ['nullable', 'string', 'max:200'],
            'types' => ['nullable', 'array'],
            'types.*' => ['string', Rule::in(MemoryType::values())],
            'from' => ['bail', 'nullable', 'date_format:Y-m-d'],
            'to' => ['bail', 'nullable', 'date_format:Y-m-d', ...($fromIsADay ? ['after_or_equal:from'] : [])],
            'children' => ['nullable', 'array'],
            'children.*' => ['integer', 'exists:children,id'],
            'user_id' => ['nullable', 'integer', 'exists:users,id'],
        ];
    }

    /**
     * Normalize request input into the shape SearchService expects.
     *
     * An empty `types` or `children` is null and filters nothing. A repeated
     * entry counts once: every repeat of a type is another condition in SQL.
     *
     * @return array{types: array<int, string>, from: Carbon|null, to: Carbon|null, children: array<int, int>, user_id: int|null}
     */
    public function filters(): array
    {
        return [
            'types' => array_values(array_unique($this->validated('types') ?? [])),
            'from' => $this->validated('from') ? Carbon::parse($this->validated('from')) : null,
            'to' => $this->validated('to') ? Carbon::parse($this->validated('to')) : null,
            'children' => array_values(array_unique(array_map('intval', $this->validated('children') ?? []))),
            'user_id' => $this->validated('user_id') ? (int) $this->validated('user_id') : null,
        ];
    }

    public function searchTerm(): string
    {
        return (string) $this->validated('q', '');
    }
}
