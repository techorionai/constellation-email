# Providers

A provider sends the email. The service has one port for it, `mailsender.Sender`. A provider is an adapter behind this port. The option `EMAIL_PROVIDER` selects the adapter at start. The domain, the ports, the application layer, and the handlers do not know which provider runs.

| Value | Adapter | Delivery notifications |
| ----- | ------- | ---------------------- |
| `smtp` | `internal/adapters/smtp` | No |
| `ses` | `internal/adapters/ses`, with `internal/adapters/sns` and `internal/adapters/sesnotify` for the notifications | Yes |

A value that is not in this table stops the start. The error names `EMAIL_PROVIDER` and lists the permitted values. To swap the provider, change `EMAIL_PROVIDER` and the config section of the new provider. No code changes.

## The port

```go
type Sender interface {
    Send(ctx context.Context, msg OutboundMessage) (domain.SendResult, error)
    Capabilities() Capabilities
}
```

`OutboundMessage` has the message ID, the envelope sender, the envelope recipients, and the RFC 5322 bytes that `domain.BuildMessage` makes. The types of the port are domain types and standard types only.

A provider that accepts a message, also for only some recipients, gives a `domain.SendResult` and no error. The result has the reference of the provider, the `Message-ID` header that the provider sent, and the recipients that it rejected. An error is a `*domain.SendError` or an error of the context. No other error type and no text of the provider leaves an adapter.

| Kind of `SendError` | Meaning | What the service does |
| ------------------- | ------- | --------------------- |
| `transient` | A temporary failure of the send | Retry |
| `provider_unavailable` | An error of the configuration or of the account of the provider, for example authentication or TLS | Retry, write an `error` log record with the reason code, and count the result `provider_error` |
| `permanent` | The provider refuses this message | Each pending recipient fails with `permanent_rejection` |

A rejection of one recipient has the kind `mailbox_gone`, `permanent`, or `transient`. A rejection `mailbox_gone` makes a suppression with the reason `bounce`. A rejection `permanent` does not.

## Message-ID

The service sets `Message-ID` to `<message-id@from-domain>` with the UUID of the message. The value is the same for each attempt. A provider can replace it, and Amazon SES does. The result of the adapter gives the value that the provider sent, and the service keeps it in the column `message_id_header`. A receiver and the later threading use the stored value. The API gives the stored value as `messageIdHeader` of the `Message` after the provider accepted the message.

## The contract test suite

The package `internal/ports/mailsender/sendertest` has `Run(t, Harness)`. Each adapter calls it in its tests with a harness for the provider or for an emulator. The cases C1 to C13 check the content of the message, the envelope, the result, the errors, and the limits. A case that needs an optional function of the harness is skipped when the harness has no such function. A harness can also give a skip reason for a case with `SkipReason`. The harness of the SES tests skips C9 and C13 with the reason that SES gives no rejection for each recipient at send. The harness of the SMTP tests with Mailpit has no `DeferAddress`, because Mailpit cannot give a 4xx reply for one recipient. The run with the test server of the process (`smtptest`) gives all functions and skips no case. The in-memory adapter also passes the suite.

## Add a provider

1. Add `internal/adapters/<provider>/`. It implements `mailsender.Sender` and maps each provider error and reply to the domain types. No text of a reply leaves the adapter.
2. Call `sendertest.Run` in its tests with a harness for an emulator or a test server.
3. Add the SDK prefix to `internal/archtest/forbidden.go` and to the deny lists of `.golangci.yml`. The depguard rule `adapter-<provider>` is there for the adapters of this repository.
4. Add a config section `EMAIL_<PROVIDER>__*`. Add a file `internal/services/providers_<provider>.go` with the config checks and the `build` function, and an entry in the map `providers` of `internal/services/providers.go`. Do not change `services.go`. A test gives options to the provider with `services.WithProviderOptions`, and the provider file defines the type of the options.
5. If the provider sends delivery notifications, add a decoder for the port `providernotices` and call `noticestest.Run` in its tests. Return the decoder from the `build` function of the map entry. See [Architecture](architecture.md).

## SMTP

The SMTP adapter uses `net/smtp` and sends the RFC 5322 bytes with the `DATA` command. It makes one connection for each send.

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `EMAIL_SMTP__HOST` | none | Required |
| `EMAIL_SMTP__PORT` | `587` | 1 to 65535 |
| `EMAIL_SMTP__TLS` | `starttls` | `starttls`, `implicit`, or `none` |
| `EMAIL_SMTP__ALLOW_INSECURE` | `false` | Must be `true` for `TLS=none` |
| `EMAIL_SMTP__USERNAME` | empty | An empty value sends with no authentication. A user name needs TLS |
| `EMAIL_SMTP__PASSWORD_SECRET` | `smtp/password` | The name of the secret with the password |
| `EMAIL_SMTP__HELO_NAME` | the host name | The name in the `EHLO` command |
| `EMAIL_SMTP__CA_FILE` | empty | A PEM file with the root certificates. The default is the roots of the system |
| `EMAIL_SMTP__TIMEOUT` | `30s` | 1 s to 120 s. The limit of one send |
| `EMAIL_SMTP__MAX_MESSAGE_BYTES` | `10485760` | 4 MiB to 100 MiB |

- TLS uses version 1.2 or later and checks the host name. The mode `none` has no TLS and needs `ALLOW_INSECURE=true`. Use it for a test server such as Mailpit only.
- Authentication is `PLAIN` and only on a TLS connection.
- The password is in the secrets store (see [Operations](operations.md)). The adapter reads it at start and keeps it in memory.

### The map of the errors

| Reply or error | Result |
| -------------- | ------ |
| A TLS error, `530`, `534`, `535`, or `538` | `provider_unavailable` with the reason `tls_failed` or `auth_failed` |
| A `4xx` reply to `MAIL`, `DATA`, or the end of data | `transient` |
| A timeout or a network error | `transient` with the reason `timeout` or `connection_failed` |
| A `4xx` reply to `RCPT` | A `transient` rejection of the recipient |
| A `530`, `534`, `535`, or `538` reply to `RCPT` | `provider_unavailable` with the reason `auth_failed` |
| A `5xx` reply to `RCPT` with an enhanced code 5.7.x, for example `554 5.7.1 relay access denied` | `provider_unavailable` with the reason `policy_refused`. The relay or the account refuses, not the recipient. The worker tries again |
| A `5xx` reply to `RCPT` with the code 5.1.1, 5.1.2, 5.1.3, 5.1.6, or 5.1.10 | A `mailbox_gone` rejection |
| Another `5xx` reply to `RCPT` | A `permanent` rejection |
| A `5xx` reply to `AUTH` | `provider_unavailable` with the reason `auth_failed` |
| A `4xx` reply to `AUTH`, a reset connection, a timeout, or an end of file at `AUTH` | `transient`, with the reason `temporary_failure`, `connection_failed`, or `timeout` |
| A `5xx` reply to `MAIL`, `DATA`, or the end of data | `permanent` |
| The `SIZE` value of the server is less than the message | `permanent` with the reason `message_too_large`, and no `DATA` |

If the server rejects each recipient, the adapter sends no `DATA` and returns the rejections with no error.

### No text of a reply

A reply often has the address of the recipient, for example `550 5.1.1 <a@example.test>: Recipient address rejected`. The adapter keeps only the code of the reply and the enhanced status code. The text of a `SendError` has the kind and a fixed reason code. No log record, span, event, or audit entry has a text of a reply.

### No delivery notification

An SMTP server reports only that it accepted the message. The recipients stay `sent` after a send. The SMTP provider has no decoder, so the route of the notifications gives 403 for it.

## SES

The SES adapter uses the SES API v2 operation `SendEmail` with raw content. The raw content is the same RFC 5322 message that the SMTP adapter sends. A bcc recipient is in the envelope and not in the headers.

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `EMAIL_SES__REGION` | none | Required |
| `EMAIL_SES__CONFIGURATION_SET` | empty | Optional. Event publishing needs it |
| `EMAIL_SES__ACCESS_KEY_ID` | empty | An empty value uses the default AWS chain: environment, container role, or instance role. A role is the best practice, and it has no secret |
| `EMAIL_SES__SECRET_ACCESS_KEY_SECRET` | `ses/secret-access-key` | The name of the secret with the secret access key. The service reads it only if `ACCESS_KEY_ID` is set |
| `EMAIL_SES__ENDPOINT` | empty | The SES endpoint, for an emulator. It must be `https` unless `ALLOW_INSECURE=true`. It is not used for S3 (see `EMAIL_SES__INBOUND__S3_ENDPOINT`) |
| `EMAIL_SES__ALLOW_INSECURE` | `false` | Permits an `http` endpoint |
| `EMAIL_SES__TIMEOUT` | `30s` | 1 s to 120 s. The limit of one send |
| `EMAIL_SES__MAX_MESSAGE_BYTES` | `10485760` | 4 MiB to 28 MiB |
| `EMAIL_SES__SNS__TOPIC_ARNS` | none | Required. 1 to 10 topic ARNs, separated by commas |
| `EMAIL_SES__SNS__MAX_AGE` | `1h` | 5 minutes to 24 hours. It must be less than the retention period of the notification IDs |

The limit of 28 MiB (29360128 bytes) is below the SES limit of 40000000 bytes after the base64 encoding. A message that is larger than the limit gives a `permanent` failure. SES accepts 50 recipients for each message. The SDK does not retry. The worker of the service retries.

The `Message-ID` header that SES sends is `<MessageId@email.amazonses.com>` for the region `us-east-1` and `<MessageId@<region>.amazonses.com>` for the other regions. The adapter gives this value in the send result, and the service keeps it in `message_id_header`.

### The map of the errors

| SES error | Result |
| --------- | ------ |
| `AccountSuspendedException`, `SendingPausedException`, `MailFromDomainNotVerifiedException`, `NotFoundException` (configuration set), and the authentication errors (`AccessDeniedException`, `UnrecognizedClientException`, `InvalidClientTokenId`, `InvalidSignatureException`, `SignatureDoesNotMatch`, `ExpiredTokenException`, no credentials) | `provider_unavailable`. An administrator can fix the account or the configuration, so the message stays in the queue and does not fail after one attempt |
| `TooManyRequestsException`, `LimitExceededException`, a throttle error | `transient` with the reason `throttled` |
| An HTTP 5xx status, a timeout, a network error | `transient` with the reason `provider_error`, `timeout`, or `connection_failed` |
| `MessageRejected`, `BadRequestException` | `permanent` |
| An error code that the adapter does not know | `transient` with the reason `unknown_error`. The retry limit of the worker ends the retries |

SES gives no rejection for each recipient at the send, so the result of a send has no rejected recipient. A bounce comes later in a notification.

### No text of an SDK error

An SES error text can have an address, for example the `MessageRejected` text for an identity that is not verified. The adapter keeps only the error code and the HTTP status. The text of a `SendError` has the kind and a fixed reason code.

### Set up the notifications

1. Make an SNS topic. Set the attribute `SignatureVersion` to `2`. The service refuses a message with version 1, because it uses SHA1.
2. Give the SES identity or the configuration set the topic for the delivery, bounce, and complaint notifications. Use one form: the identity notifications or the event publishing with a configuration set. Do not use both. If both are on, SES sends each event two times. The service ignores the second event, but it costs requests.
3. Subscribe the HTTPS endpoint `https://<public host>/v1/provider-notifications/ses` to the topic. The service confirms the subscription after it checks the signature of the confirmation message.
4. Set the topic ARN in `EMAIL_SES__SNS__TOPIC_ARNS`. A message of another topic is refused with 403.
5. Set an SNS delivery retry policy for the HTTPS subscription. A flood of refused requests from one source can use the limit of that source for a short time, and the retry policy gives time to recover.
6. Open the endpoint on a reverse proxy that has a public certificate. SNS must connect with HTTPS. If a reverse proxy runs in front of the service, set `EMAIL_HTTP__TRUSTED_PROXIES`, so that the limit of refused requests uses the address of the client and not the address of the proxy.
7. Limit who can publish to the topic. SNS signs each message that a publisher sends, so the signature does not prove that SES made the message. A principal that can publish to the topic can forge a complaint and suppress a recipient. Set a topic policy that allows `sns:Publish` only for the SES service principal, with the account and the identity as conditions. Replace the placeholders:

   ```json
   {
     "Version": "2012-10-17",
     "Statement": [
       {
         "Sid": "AllowSESPublish",
         "Effect": "Allow",
         "Principal": { "Service": "ses.amazonaws.com" },
         "Action": "sns:Publish",
         "Resource": "arn:aws:sns:<region>:<account>:<topic>",
         "Condition": {
           "StringEquals": { "aws:SourceAccount": "<account>" },
           "StringLike": { "aws:SourceArn": "arn:aws:ses:<region>:<account>:*" }
         }
       }
     ]
   }
   ```

   Give no other principal `sns:Publish` on the topic.

The IAM actions that the service needs are `ses:SendEmail` and `ses:SendRawEmail` on the ARN of the sender identity and on the ARN of the configuration set. The service needs no SNS permission.

### What the service checks in a notification

In this order: the body is a JSON object of 512 KiB or less, the type is `Notification`, `SubscriptionConfirmation`, or `UnsubscribeConfirmation`, the signature version is `2`, the topic is in the list, the timestamp is not older than `EMAIL_SES__SNS__MAX_AGE` and not more than 5 minutes in the future, the certificate URL is `https` on a host `sns.<region>.amazonaws.com` with the region of the topic and a file name `SimpleNotificationService-<hex>.pem`, the certificate chains to the roots of the system, and the signature is valid. The service makes no network request for a message that fails one of the first 6 checks. The certificate download has a timeout of 5 seconds, a size limit of 16 KiB, and no redirect. A network failure or a status 5xx of the download gives 503, so SNS sends the message again. A certificate that is not valid gives 403. A cache keeps at most 32 certificates for 24 hours.

For a subscription confirmation, the service sends one `GET` to the `SubscribeURL` after all checks. The URL must have the same host rules, the path `/`, the action `ConfirmSubscription`, and the signed topic ARN. The `GET` has no redirect and a timeout of 5 seconds.

### Test the SES adapter with a real account

The tests use the MiniStack emulator. They do not use the real AWS service, and the emulator does not sign SNS messages. Do this check by hand once for each new account or region:

1. Send a message with the API to the SES mailbox simulator addresses `success@simulator.amazonses.com`, `bounce@simulator.amazonses.com`, and `complaint@simulator.amazonses.com`.
2. Read the `Message-ID` header of a received message. It must equal `message_id_header` of the message.
3. Check that the recipient statuses change to `delivered`, `bounced`, and `complained`, and that the bounce and the complaint make a suppression.

### Receive email with SES

Inbound email is off by default. Set `EMAIL_INBOUND__ENABLED=true` to store received messages. The provider-neutral settings are in [Configuration](configuration.md).

| Variable | Default | Rule |
| -------- | ------- | ---- |
| `EMAIL_SES__INBOUND__S3_BUCKET` | empty | The bucket of the S3 action. An empty value means that the service has no stored form. It then refuses a notice with a stored message with 403 `notification_refused` |
| `EMAIL_SES__INBOUND__S3_PREFIX` | empty | The start of each object key of the S3 action |
| `EMAIL_SES__INBOUND__S3_REGION` | `EMAIL_SES__REGION` | The region of the bucket |
| `EMAIL_SES__INBOUND__S3_ENDPOINT` | empty | The S3 endpoint, for an emulator. It must be `https` unless `EMAIL_SES__ALLOW_INSECURE=true`. It is not the SES endpoint: `EMAIL_SES__ENDPOINT` is for SES only, and the S3 client does not use it |
| `EMAIL_SES__INBOUND__S3_TIMEOUT` | `60s` | 5 s to 300 s. It must be less than `EMAIL_INBOUND__PROCESS_TIMEOUT` |

The service reads these variables only if `EMAIL_PROVIDER=ses`. The S3 client uses the credentials and the insecure rule (`EMAIL_SES__ALLOW_INSECURE`) of the SES settings. It has its own endpoint setting. With no `EMAIL_SES__INBOUND__S3_ENDPOINT`, the client uses the AWS S3 endpoint of the region.

Set up SES receiving:

1. Verify a domain or a subdomain for receiving. Add the MX record of the SES region to the DNS zone. SES receiving is not in each region. Use a region of the current list: https://docs.aws.amazon.com/ses/latest/dg/regions.html.
2. Make a receipt rule set and a receipt rule for the recipients.
3. Use the S3 action with an SNS topic as the recommended action. Set the bucket and the object key prefix. Do not set a KMS key on the action. The service refuses a notice of an S3 action with a KMS key (reason `ses_client_side_encryption`), because the service has no client-side decryption. Use the default encryption of the bucket (SSE-S3 or SSE-KMS). It is transparent for the service.
4. The SNS action with the encoding `BASE64` is for messages of 150 KB or less. SES bounces a larger message with this action. The notice has the message.
5. Set the topic of the action in `EMAIL_SES__SNS__TOPIC_ARNS`, and subscribe the endpoint of the service to it (see "Set up the notifications").
6. Add a bucket policy that permits `s3:PutObject` for the principal `ses.amazonaws.com`, with the conditions `AWS:SourceAccount` and `AWS:SourceArn`:

   ```json
   {
     "Version": "2012-10-17",
     "Statement": [
       {
         "Sid": "AllowSESPut",
         "Effect": "Allow",
         "Principal": { "Service": "ses.amazonaws.com" },
         "Action": "s3:PutObject",
         "Resource": "arn:aws:s3:::<bucket>/<prefix>*",
         "Condition": {
           "StringEquals": { "AWS:SourceAccount": "<account>" },
           "StringLike": { "AWS:SourceArn": "arn:aws:ses:<region>:<account>:receipt-rule-set/*" }
         }
       }
     ]
   }
   ```

7. Give the service the IAM action `s3:GetObject` on the bucket and the prefix. It needs no other S3 action. The service does not delete an object.
8. Add an S3 lifecycle rule that deletes the objects after 3 days or more. The service reads an object for the time `EMAIL_INBOUND__MAX_AGE` (24 hours by default) at most.

The service checks the store location of an `S3` action against the bucket and the prefix of the configuration, before it stores the row. The S3 adapter repeats the check before each request. A notice for another location gives 403 `notification_refused`.

#### Test receiving with a real account

The tests use the MiniStack emulator for S3. The emulator does not receive mail, so the tests post signed SNS notices that the tests build. Do this check by hand once for each new account or region: send a message from a mail client to an address of the receiving domain, and check that the service has an `available` message and that `InboundMessages_get` gives the same subject.
