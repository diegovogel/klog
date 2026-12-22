<?php

namespace App\Http\Requests\Settings;

use App\Enums\UserRole;
use App\Models\User;
use Closure;
use Illuminate\Foundation\Http\FormRequest;
use Illuminate\Validation\Rule;

class InviteUserRequest extends FormRequest
{
    protected $errorBag = 'invite';

    public function authorize(): bool
    {
        return true;
    }

    /**
     * @return array<string, array<int, \Illuminate\Contracts\Validation\ValidationRule|Closure|string>>
     */
    public function rules(): array
    {
        return [
            'name' => ['required', 'string', 'max:255'],
            'email' => ['required', 'email', 'max:255', function (string $attribute, mixed $value, Closure $fail): void {
                // As the unique rule: not asked once the address has failed.
                if (! $this->getValidatorInstance()->errors()->has($attribute) && User::emailTaken($value)) {
                    $fail('validation.unique')->translate();
                }
            }],
            'role' => ['required', Rule::in(UserRole::values())],
        ];
    }
}
