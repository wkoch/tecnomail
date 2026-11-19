const hoursForm = document.querySelector('#analysis-hours');

if (hoursForm) {
    const start = hoursForm.elements.namedItem('start');
    const end = hoursForm.elements.namedItem('end');

    function validateHours() {
        const invalidOrder = start.value && end.value && end.value <= start.value;
        end.setCustomValidity(invalidOrder ? 'O horário de fim deve ser posterior ao horário de início.' : '');
    }

    hoursForm.addEventListener('input', validateHours);
    hoursForm.addEventListener('change', validateHours);
    validateHours();
}
