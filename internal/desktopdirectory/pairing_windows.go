package desktopdirectory

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"
)

func approveConnection(ctx context.Context, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	text, err := windows.UTF16PtrFromString("Connect the Tableau pane showing " + code + "?\n\nChoose Yes only if you see this code in Tableau Desktop.")
	if err != nil {
		return err
	}
	title, _ := windows.UTF16PtrFromString(extensionName)
	response, err := windows.MessageBox(0, text, title, windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2|windows.MB_SETFOREGROUND)
	if err != nil {
		return errors.New("Windows could not display the connection request. Use the command below to connect.")
	}
	if response != 6 { // IDYES
		return errors.New("Connection canceled.")
	}
	return ctx.Err()
}
