// Instead of sending the code by email, write it where the test can read it.
onMailerRecordOTPSend((e) => {
  $os.writeFile(__hooks + "/../otp.txt", e.meta.password, 0o600)
})
