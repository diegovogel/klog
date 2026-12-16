<?php

namespace App\Http\Requests;

use App\Enums\MimeType;
use Illuminate\Foundation\Http\FormRequest;
use Illuminate\Validation\Validator;

class StoreMemoryRequest extends FormRequest
{
    public function authorize(): bool
    {
        return true;
    }

    /**
     * Drop empty clipping rows. Only an array is filtered: a scalar or null
     * `clippings` is left for the rules, so a scalar gets the array message
     * and null means no clippings.
     */
    protected function prepareForValidation(): void
    {
        $clippings = $this->input('clippings');

        if (is_array($clippings)) {
            $this->merge([
                'clippings' => array_values(array_filter(
                    $clippings,
                    fn ($url) => filled($url),
                )),
            ]);
        }
    }

    /**
     * `memory_date` takes only the form's `Y-m-d`. The `date` rule would also
     * pass anything PHP's date parser reads (`10 January 2026`, `@1700000000`),
     * and a compact `20260114` would then be stored as a Unix timestamp.
     * `bail` stops at the format message, so `before_or_equal` only ever
     * compares a `Y-m-d` value.
     *
     * @return array<string, array<mixed>>
     */
    public function rules(): array
    {
        // The multipart fallback must honour the same ceiling as the chunked
        // flow (config max_file_size), capped at the practical 100 MB request
        // limit. This keeps the demo's smaller cap from being bypassed by a
        // no-JS / crafted multipart POST while leaving production at 100 MB.
        $maxKilobytes = min((int) (config('klog.uploads.max_file_size') / 1024), 102400);

        return [
            'title' => ['nullable', 'string', 'max:255'],
            'memory_date' => ['bail', 'required', 'date_format:Y-m-d', 'before_or_equal:today'],
            'content' => ['nullable', 'string', 'max:65535'],
            'clippings' => ['nullable', 'array'],
            'clippings.*' => ['required', 'url:http,https', 'max:2048'],
            'media' => ['nullable', 'array', 'max:20'],
            'media.*' => [
                'file',
                'mimetypes:'.implode(',', MimeType::acceptedValues()),
                'max:'.$maxKilobytes,
            ],
            'uploads' => ['nullable', 'array', 'max:20'],
            'uploads.*' => ['required', 'uuid'],
            'children' => ['nullable', 'array'],
            'children.*' => ['required', 'integer', 'exists:children,id'],
            'new_children' => ['nullable', 'array'],
            'new_children.*' => ['required', 'string', 'max:100'],
            'tags' => ['nullable', 'array'],
            'tags.*' => ['required', 'integer', 'exists:tags,id,deleted_at,NULL'],
            'new_tags' => ['nullable', 'array'],
            'new_tags.*' => ['required', 'string', 'max:100'],
        ];
    }

    /**
     * Cap direct files and chunked uploads together at 20. Only arrays are
     * counted: a scalar `media` or `uploads` already fails the array rule,
     * and null means none.
     */
    public function withValidator(Validator $validator): void
    {
        $validator->after(function (Validator $validator) {
            $media = $this->file('media', []);
            $uploads = $this->input('uploads', []);
            $mediaCount = is_array($media) ? count($media) : 0;
            $uploadCount = is_array($uploads) ? count($uploads) : 0;

            if ($mediaCount + $uploadCount > 20) {
                $validator->errors()->add('media', 'You may upload a maximum of 20 files.');
            }
        });
    }

    /**
     * @return array<string, string>
     */
    public function messages(): array
    {
        $maxMegabytes = (int) (min((int) (config('klog.uploads.max_file_size') / 1024), 102400) / 1024);

        return [
            'clippings.*.required' => 'Each clipping must have a URL.',
            'clippings.*.url' => 'Each clipping must be a valid URL.',
            'clippings.*.max' => 'Each URL must be 2048 characters or fewer.',
            'media.max' => 'You may upload a maximum of 20 files.',
            'media.*.mimetypes' => 'Each file must be a supported image, video, or audio format.',
            'media.*.max' => "Each file must be {$maxMegabytes} MB or smaller.",
        ];
    }
}
