package utils

import (
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net/smtp"
	"os"
	"strings"
)

func SendOTPEmail(email, otp string) error {
	return sendMail(email, "Your OTP Code",
		fmt.Sprintf("Your OTP code is: %s\nThis code will expire in 5 minutes.", otp))
}

// SendPasswordResetEmail emails the code for POST /auth/reset-password.
func SendPasswordResetEmail(email, otp string) error {
	return sendMail(email, "Reset your Dailzo password",
		fmt.Sprintf("Your password reset code is: %s\nThis code will expire in 5 minutes.\n\n"+
			"If you didn't ask to reset your password, you can ignore this email.", otp))
}

// SendSignupCodeEmail sends the code that finishes making a partner account.
func SendSignupCodeEmail(email, code string) error {
	return sendMail(email, "Your Trdin sign-up code: "+code,
		fmt.Sprintf("Hi,\n\nUse this code to finish creating your Trdin Partner account: %s\n\n"+
			"It works for 10 minutes. If you didn't ask for this, you can ignore this email.\n\n"+
			"مرحبًا،\nاستخدم هذا الرمز لإكمال إنشاء حسابك في تردين للشركاء: %s\n"+
			"يعمل لمدة 10 دقائق. إذا لم تطلبه، يمكنك تجاهل هذه الرسالة.", code, code))
}

// SendSignupExistsEmail tells the owner of an email that someone tried to
// make a new account with it, instead of a code.
func SendSignupExistsEmail(email string) error {
	return sendMail(email, "Someone tried to sign up with your email",
		"Hi,\n\nSomeone tried to create a new Trdin Partner account with this email, but you already have one.\n\n"+
			"If it was you, sign in, or use Forgot password on the sign-in screen. "+
			"If it wasn't you, you can ignore this email: your account hasn't changed.\n\n"+
			"مرحبًا،\nحاول أحدهم إنشاء حساب جديد في تردين للشركاء بهذا البريد، لكن لديك حسابًا بالفعل.\n"+
			"إذا كنت أنت، سجّل الدخول أو استخدم «نسيت كلمة المرور». وإذا لم تكن أنت، تجاهل هذه الرسالة؛ حسابك لم يتغير.")
}

// SendJoinFixEmail tells a partner Trdin needs one part of their sign-up
// changed: which part (step, in English and Arabic) and Trdin's note.
func SendJoinFixEmail(email, stepEn, stepAr, note string) error {
	return sendMail(email, "Trdin needs one change to your sign-up",
		fmt.Sprintf("Hi,\n\nWe checked your Trdin Partner sign-up and need one change before we can approve it.\n\n"+
			"Part to change: %s\nWhat we need: %s\n\n"+
			"Open the Trdin Partner app and sign in: only this part is open to change, everything else you sent is kept. "+
			"Then send it again.\n\n"+
			"مرحبًا،\nراجعنا طلب انضمامك إلى تردين للشركاء ونحتاج إلى تعديل واحد قبل الموافقة عليه.\n\n"+
			"الجزء المطلوب تعديله: %s\nالمطلوب: %s\n\n"+
			"افتح تطبيق تردين للشركاء وسجّل الدخول: هذا الجزء فقط مفتوح للتعديل، وكل ما أرسلته غيره محفوظ. ثم أرسل الطلب مرة أخرى.",
			stepEn, note, stepAr, note))
}

// SendStaffInviteEmail tells a new Trdin team member how to set their
// password and sign in.
func SendStaffInviteEmail(email, name string) error {
	return sendMail(email, "You've been added to the Trdin team",
		fmt.Sprintf("Hi %s,\n\nYou've been added to Trdin's support team.\n\n"+
			"To sign in: open the Trdin Partner app, tap \"Trdin team? Sign in\", then \"Forgot password?\". "+
			"Enter this email address (%s) to get a code and set your password.", name, email))
}

// SendEmail sends a plain-text email, such as admin's onboarding reminder.
func SendEmail(to, subject, body string) error {
	return sendMail(to, subject, body)
}

// buildMail is the message as sent: headers, then the body. Line breaks in
// an address or subject are refused, so no text can add headers (a Bcc to
// someone else, say); the subject is encoded and the body declared UTF-8, so
// Arabic arrives readable.
func buildMail(from, to, subject, body string) (string, error) {
	for _, v := range []string{from, to, subject} {
		if strings.ContainsAny(v, "\r\n") {
			return "", errors.New("email header contains a line break")
		}
	}
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")
	return "From: " + from + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n" +
		"\r\n" + body, nil
}

func sendMail(email, subject, body string) error {
	from := os.Getenv("SMTP_EMAIL")
	password := os.Getenv("SMTP_PASSWORD")
	smtpHost := os.Getenv("SMTP_HOST")
	smtpPort := os.Getenv("SMTP_PORT")

	if from == "" || password == "" || smtpHost == "" || smtpPort == "" {
		return fmt.Errorf("email configuration not set")
	}

	message, err := buildMail(from, email, subject, body)
	if err != nil {
		return err
	}

	// Send email with optimized SMTP client
	auth := smtp.PlainAuth("", from, password, smtpHost)

	// Create SMTP client
	client, err := smtp.Dial(smtpHost + ":" + smtpPort)
	if err != nil {
		return err
	}
	defer client.Close()

	// Start TLS if available
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err = client.StartTLS(&tls.Config{ServerName: smtpHost}); err != nil {
			return err
		}
	}

	// Authenticate
	if err = client.Auth(auth); err != nil {
		return err
	}

	// Set sender and recipient
	if err = client.Mail(from); err != nil {
		return err
	}
	if err = client.Rcpt(email); err != nil {
		return err
	}

	// Send data
	w, err := client.Data()
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(message))
	if err != nil {
		return err
	}
	err = w.Close()
	if err != nil {
		return err
	}

	// Send QUIT
	err = client.Quit()
	if err != nil {
		return err
	}

	return nil
}

// ErrNoSMSProvider: no SMS service is set up, so a phone code can't be sent.
var ErrNoSMSProvider = errors.New("no SMS provider is configured")

// SendOTPSMS sends a sign-in code by SMS. No SMS service is wired in yet.
// For local testing, SMS_CONSOLE_OTP=on prints the code to the server
// console instead; it is off by default because anyone who can read a live
// server's logs could then sign in as any customer.
func SendOTPSMS(phone, otp string) error {
	if os.Getenv("SMS_CONSOLE_OTP") == "on" {
		fmt.Printf("SMS OTP to %s: %s\n", phone, otp)
		return nil
	}
	return ErrNoSMSProvider
}
