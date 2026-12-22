<?php

namespace App\Http\Controllers;

use App\Enums\UserRole;
use App\Http\Requests\Settings\InviteUserRequest;
use App\Http\Requests\Settings\UpdateUserRoleRequest;
use App\Models\User;
use App\Services\InviteRefusedException;
use App\Services\LastAdminException;
use App\Services\UserInviteService;
use Illuminate\Database\UniqueConstraintViolationException;
use Illuminate\Http\RedirectResponse;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\DB;
use Illuminate\Validation\ValidationException;

class UserManagementController extends Controller
{
    public function __construct(private UserInviteService $invites) {}

    public function invite(InviteUserRequest $request): RedirectResponse
    {
        try {
            $this->invites->invite([
                'name' => $request->validated('name'),
                'email' => $request->validated('email'),
                'role' => UserRole::from($request->validated('role')),
            ]);
        } catch (UniqueConstraintViolationException $e) {
            // The same invite sent twice at once passes validation twice, and
            // the second insert finds the first one's user. The driver's own
            // text names the column; the outer message also holds the values.
            if (! str_contains((string) $e->getPrevious()?->getMessage(), 'users.email')) {
                return $this->inviteMailFailed($e);
            }

            throw ValidationException::withMessages([
                'email' => __('validation.unique', ['attribute' => 'email']),
            ])->errorBag('invite');
        } catch (\Throwable $e) {
            return $this->inviteMailFailed($e);
        }

        return redirect()->route('settings')->with('success', 'Invitation sent.');
    }

    public function resendInvite(Request $request, User $user): RedirectResponse
    {
        try {
            $this->invites->resend($user);
        } catch (InviteRefusedException $e) {
            return redirect()->route('settings')->withErrors(['invite' => $e->getMessage()]);
        } catch (\Throwable $e) {
            return $this->inviteMailFailed($e);
        }

        return redirect()->route('settings')->with('success', 'Invitation resent.');
    }

    public function updateRole(UpdateUserRoleRequest $request, User $user): RedirectResponse
    {
        $newRole = UserRole::from($request->validated('role'));

        if ($user->id === $request->user()->id && $newRole !== UserRole::ADMIN) {
            return redirect()->route('settings')->withErrors(['role' => 'You cannot demote yourself.']);
        }

        try {
            DB::transaction(function () use ($user, $newRole) {
                // Lock the target row + the active-admin set so two concurrent
                // role changes can't both observe count > 1 and leave zero
                // active admins.
                $locked = User::query()->lockForUpdate()->findOrFail($user->id);

                if ($locked->isAdmin() && $locked->isActive() && $newRole !== UserRole::ADMIN
                    && $this->adminCountForUpdate() <= 1) {
                    throw new LastAdminException('At least one admin must remain.');
                }

                $locked->forceFill(['role' => $newRole])->save();
            });
        } catch (LastAdminException $e) {
            return redirect()->route('settings')->withErrors(['role' => $e->getMessage()]);
        } catch (\Throwable $e) {
            report($e);

            return redirect()->route('settings')->withErrors(['role' => 'Could not change the role. Try again.']);
        }

        return redirect()->route('settings')->with('success', 'Role updated.');
    }

    public function deactivate(Request $request, User $user): RedirectResponse
    {
        if ($user->id === $request->user()->id) {
            return redirect()->route('settings')->withErrors(['deactivate' => 'You cannot deactivate yourself.']);
        }

        try {
            DB::transaction(function () use ($user) {
                $locked = User::query()->lockForUpdate()->findOrFail($user->id);

                if ($locked->isAdmin() && $locked->isActive() && $this->adminCountForUpdate() <= 1) {
                    throw new LastAdminException('At least one active admin must remain.');
                }

                $locked->deactivate();
            });
        } catch (LastAdminException $e) {
            return redirect()->route('settings')->withErrors(['deactivate' => $e->getMessage()]);
        } catch (\Throwable $e) {
            report($e);

            return redirect()->route('settings')->withErrors(['deactivate' => 'Could not deactivate the user. Try again.']);
        }

        return redirect()->route('settings')->with('success', 'User deactivated.');
    }

    public function reactivate(Request $request, User $user): RedirectResponse
    {
        $user->reactivate();

        return redirect()->route('settings')->with('success', 'User reactivated.');
    }

    private function adminCount(): int
    {
        return User::query()
            ->where('role', UserRole::ADMIN)
            ->active()
            ->count();
    }

    /**
     * Like adminCount() but locks the matching rows so concurrent
     * role/deactivate transactions serialize on the same admin pool.
     */
    private function adminCountForUpdate(): int
    {
        return User::query()
            ->where('role', UserRole::ADMIN)
            ->active()
            ->lockForUpdate()
            ->count();
    }

    /**
     * A failed invite or resend: the failure is reported, and the admin sees a
     * fixed text, never the exception's own message.
     */
    private function inviteMailFailed(\Throwable $e): RedirectResponse
    {
        report($e);

        return redirect()->route('settings')
            ->withErrors(['invite' => 'Could not send the invitation. Check the mail configuration and try again.']);
    }
}
