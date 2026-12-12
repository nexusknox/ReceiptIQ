// Fill hidden time zone fields from the browser so new accounts display
// dates in the user's local time. The server validates the value.
document.querySelectorAll("input[data-detect-timezone]").forEach((input) => {
    try {
        input.value = Intl.DateTimeFormat().resolvedOptions().timeZone || "";
    } catch (_) {
        // Leave empty: the server falls back to UTC.
    }
});

// Prevent double submission of forms: disable the submit button once a
// form is submitted.
document.addEventListener("submit", (event) => {
    const form = event.target;
    if (!(form instanceof HTMLFormElement)) return;
    form.querySelectorAll('button[type="submit"]').forEach((btn) => {
        btn.disabled = true;
    });
});
