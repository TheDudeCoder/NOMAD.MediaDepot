// Package event names what the log reports. The IDs appear in the log, in
// messages on screen and in docs/troubleshooting.md. An ID never changes its
// meaning and is never used again for something else.
package event

// Starting and stopping.
const (
	Ready     = "MD1001"
	Stopping  = "MD1002"
	LoginOff  = "MD1003"
	Migrated  = "MD1004"
	WebServer = "MD1005"
)

// Downloads.
const (
	Queued              = "MD2001"
	DownloadStarted     = "MD2002"
	DownloadCompleted   = "MD2003"
	DownloadStopped     = "MD2004" // by the user
	DownloadRefused     = "MD2005"
	TransferRetry       = "MD2006"
	DownloadInterrupted = "MD2007" // by a restart
	QueueError          = "MD2008"
	PartialNotDeleted   = "MD2009"
	NotQueued           = "MD2010"
	DownloadTooLong     = "MD2011"
	UserAction          = "MD2012"
)

// Media drive and library.
const (
	FolderNotOpen     = "MD3001"
	FolderNotWritable = "MD3002"
	FolderNotChosen   = "MD3003"
	WrongDrive        = "MD3004"
	MarkerUnreadable  = "MD3005"
	NoSpace           = "MD3006"
	SpaceUnknown      = "MD3007"
	DriveReady        = "MD3008"
	DriveError        = "MD3009"
	LinkRefused       = "MD3010"
	SourceFileDamaged = "MD3011"
	Deleted           = "MD3012"
	FolderChosen      = "MD3013"
	ZIPFailed         = "MD3014"
)

// Sources.
const (
	SourceTimeout     = "MD4001"
	SourceUnreachable = "MD4002"
	SourceRefused     = "MD4003"
	SourceNotFound    = "MD4004"
	SourceTrouble     = "MD4005"
	SourceRetry       = "MD4006"
	NamesUnavailable  = "MD4007"
)

// Sign-in and settings.
const (
	SignedIn        = "MD5001"
	SignInFailed    = "MD5002"
	SignInBlocked   = "MD5003"
	AccountCreated  = "MD5004"
	PasswordChanged = "MD5005"
	AccountReset    = "MD5006"
	SettingsSaved   = "MD5007"
)

// Unexpected errors.
const (
	Unexpected = "MD9001"
	Crash      = "MD9002"
)

// Show adds the ID to a message on screen, so that it can be found in the log.
// Messages that already say all there is to know stay as they are.
func Show(message, id string) string {
	if id == "" || id == FolderNotChosen || id == NotQueued {
		return message
	}
	return message + " (" + id + ")"
}
