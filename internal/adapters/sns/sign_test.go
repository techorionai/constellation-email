package sns

import "testing"

// U6: the string to sign for each message type. The expected strings have the form
// of the examples in the AWS documentation "Verifying the signatures of Amazon
// SNS messages": each field is a name line and a value line, in alphabetical
// order, and the Subject is part of the string only if the message has it.
func TestU6_StringToSign(t *testing.T) {
	base := envelope{
		Type: "Notification", MessageID: "22b80b92-fdea-4c2c-8f9d-bdfb0c7bf324", TopicARN: "arn:aws:sns:us-west-2:123456789012:MyTopic",
		Message: "My message", Timestamp: "2012-05-02T00:54:06.655Z",
	}
	noSubject := "Message\nMy message\nMessageId\n22b80b92-fdea-4c2c-8f9d-bdfb0c7bf324\n" +
		"Timestamp\n2012-05-02T00:54:06.655Z\nTopicArn\narn:aws:sns:us-west-2:123456789012:MyTopic\nType\nNotification\n"
	withSubject := "Message\nMy message\nMessageId\n22b80b92-fdea-4c2c-8f9d-bdfb0c7bf324\nSubject\nMy subject\n" +
		"Timestamp\n2012-05-02T00:54:06.655Z\nTopicArn\narn:aws:sns:us-west-2:123456789012:MyTopic\nType\nNotification\n"
	sub := base
	sub.Type, sub.SubscribeURL, sub.Token = "SubscriptionConfirmation", "https://sns.us-west-2.amazonaws.com/?Action=ConfirmSubscription", "2336412f37"
	subscription := "Message\nMy message\nMessageId\n22b80b92-fdea-4c2c-8f9d-bdfb0c7bf324\n" +
		"SubscribeURL\nhttps://sns.us-west-2.amazonaws.com/?Action=ConfirmSubscription\nTimestamp\n2012-05-02T00:54:06.655Z\n" +
		"Token\n2336412f37\nTopicArn\narn:aws:sns:us-west-2:123456789012:MyTopic\nType\nSubscriptionConfirmation\n"
	withSub := base
	withSub.Subject, withSub.hasSubject = "My subject", true
	for name, tc := range map[string]struct {
		in   envelope
		want string
	}{
		"notification with no subject": {base, noSubject},
		"notification with a subject":  {withSub, withSubject},
		"subscription confirmation":    {sub, subscription},
	} {
		if got := stringToSign(tc.in); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
}
