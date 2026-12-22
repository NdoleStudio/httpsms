package com.httpsms.validators

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PhoneNumberValidatorTest {

    @Test
    fun isValidPhoneNumber_returnsTrueForValidNumber() {
        val isValid = PhoneNumberValidator.isValidPhoneNumber("+16502530000", "US")
        assertTrue(isValid)
    }

    @Test
    fun isValidPhoneNumber_returnsFalseForInvalidNumber() {
        val isValid = PhoneNumberValidator.isValidPhoneNumber("123", "US")
        assertFalse(isValid)
    }

    @Test
    fun formatE164_formatsCorrectly() {
        val formatted = PhoneNumberValidator.formatE164("6502530000", "US")
        assertEquals("+16502530000", formatted)
    }
}
