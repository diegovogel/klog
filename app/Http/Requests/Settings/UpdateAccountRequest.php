<?php

namespace App\Http\Requests\Settings;

use App\Models\User;
use Closure;
use Illuminate\Contracts\Validation\ValidationRule;
use Illuminate\Foundation\Http\FormRequest;
use Illuminate\Validation\Rule;

class UpdateAccountRequest extends FormRequest
{
    protected $errorBag = 'account';

    public function authorize(): bool
    {
        return $this->user() !== null;
    }

    /**
     * @return array<string, array<int, ValidationRule|string>>
     */
    public function rules(): array
    {
        return [
            'name' => ['required', 'string', 'max:255'],
            'email' => [
                'required',
                'email',
                'max:255',
                function (string $attribute, mixed $value, Closure $fail): void {
                    // An address saved unchanged is never refused, also where
                    // an older account has it in other letter case. Otherwise
                    // as the unique rule: not asked once the address has failed.
                    if ($value !== $this->user()->email
                        && ! $this->getValidatorInstance()->errors()->has($attribute)
                        && User::emailTaken($value, $this->user()->id)) {
                        $fail('validation.unique')->translate();
                    }
                },
            ],
            'current_password' => [
                'bail',
                Rule::requiredIf(fn () => $this->input('email') !== $this->user()?->email),
                'nullable',
                'string',
                'current_password',
            ],
        ];
    }

    /**
     * @return array<string, string>
     */
    public function messages(): array
    {
        return [
            'current_password.required' => 'Your current password is required to change your email address.',
            'current_password.current_password' => 'That is not your current password.',
        ];
    }
}
