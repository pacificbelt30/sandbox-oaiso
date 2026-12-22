package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/pacificbelt30/codex-dock/internal/remotecontrol"
	"github.com/pacificbelt30/codex-dock/internal/sandbox"
	"github.com/rivo/tview"
)

func (r *remotePanel) share() {
	list := tview.NewList()
	for _, w := range r.model.All {
		if w.Status != "running" || w.AgentPolicy != "interactive" || w.ID == "" {
			continue
		}
		if slices.ContainsFunc(r.status.Workers, func(vm remotecontrol.SharedVM) bool {
			return vm.Name == w.Name && vm.Ready
		}) {
			continue
		}
		list.AddItem(tview.Escape(w.Name), tview.Escape(w.Image), 0, func() { r.reviewVM(w) })
		if w.ID == r.model.SelectedID {
			list.SetCurrentItem(list.GetItemCount() - 1)
		}
	}
	if list.GetItemCount() == 0 {
		r.message("No other running VMs to share. Use a Kata VM with the built-in interactive policy, mutual TLS and a Codex lease. Review existing shares in Shared VMs.")
		return
	}
	r.menu("Share a VM", "Select a running VM to verify before sharing.\nAll paired devices can work in its /workspace.", "Choose a running VM", list, func() { r.home("") })
}

func (r *remotePanel) reviewVM(w sandbox.Worker) {
	r.read("Verifying the selected Kata VM…", func(ctx context.Context) (func(), error) {
		boot, err := r.backend.RemoteBoot(ctx, w)
		if err != nil {
			return nil, err
		}
		return func() {
			text := fmt.Sprintf("Share %s with ALL paired devices on %s?\n\nDevices can submit tasks that edit files in /workspace and use the model. Sharing alone sends no prompt.\n\nConversation  [%s] Oaiso\nImage  %s\nID  %s", w.Name, r.profile(), w.Name, w.Image, w.ID)
			r.change("Share", text, remotecontrol.Command{Action: "add", Name: w.Name, WorkerID: w.ID, Boot: boot}, "Shared "+w.Name)
		}, nil
	})
}

func sharedVMLabel(vm remotecontrol.SharedVM) string {
	if vm.Ready {
		return "ready · " + vm.Name
	}
	return "paused · " + vm.Name
}

func (r *remotePanel) shares() {
	list := tview.NewList()
	for _, vm := range r.status.Workers {
		list.AddItem(tview.Escape(sharedVMLabel(vm)), tview.Escape(vm.Thread), 0, func() {
			text := fmt.Sprintf("Stop sharing %s on %s?\n\nDisconnect this conversation and forget its binding. The VM keeps running if active.\n\nConversation  [%s] Oaiso\nThread  %s", vm.Name, r.profile(), vm.Name, vm.Thread)
			r.change("Unshare", text, remotecontrol.Command{Action: "remove", Name: vm.Name, Thread: vm.Thread}, "Unshared "+vm.Name)
		})
	}
	if list.GetItemCount() == 0 {
		r.message("No shared VMs. Choose Share a VM (A) to add one.")
		return
	}
	r.menu("Shared VMs", "Select a VM to review or stop sharing it.\nTo retry a paused VM, use Share a VM (A).", "Enter reviews a share", list, func() { r.home("") })
}

func (r *remotePanel) devices() {
	cmd := remotecontrol.Command{Action: "devices", Profile: r.host.Profile, IfSessionEnds: r.status.Expires}
	r.read("Loading paired devices…", func(ctx context.Context) (func(), error) {
		res, err := r.host.Request(ctx, cmd)
		if err != nil {
			return nil, err
		}
		return func() {
			if len(res.Devices) == 0 {
				r.message("No paired devices. Choose Pair with QR (P) or Manual code (M).")
				return
			}
			list := tview.NewList()
			for _, d := range res.Devices {
				// Display names are untrusted. Keep control characters and markup literal.
				name := strconv.Quote(d.Name)
				list.AddItem(tview.Escape(name), d.ID, 0, func() { r.revoke(d.ID, name) })
			}
			r.menu("Paired devices", "Select a device to check its ID or unpair it.", "Enter reviews a device", list, func() { r.home("") })
		}, nil
	})
}

// A server-side lookup failure must not hide the local list of blocked IDs.
func (r *remotePanel) blocked() {
	list := tview.NewList()
	for _, id := range r.status.PendingRevocations {
		list.AddItem(id, "Blocked on this host", 0, func() { r.revoke(id, "Blocked on this host") })
	}
	r.menu("Retry unpair", "These devices are blocked locally. Retry to confirm removal.", "Choose a blocked device", list, func() { r.home("") })
}

func (r *remotePanel) revoke(id, name string) {
	text := fmt.Sprintf("Unpair this device from %s?\n\nID  %s\nName  %s\n\nDisconnect the device from every shared VM. Other devices keep access.", r.profile(), id, name)
	r.change("Unpair", text, remotecontrol.Command{Action: "revoke", Name: id}, "Device unpaired")
}
