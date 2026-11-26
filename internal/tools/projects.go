package tools

// Projects, their tasks and the time tracked against them (timeslips).

import (
	"context"
	"errors"
	"fmt"

	fa "github.com/tomkp/freeagent-mcp/internal/freeagent"
)

func summarizeProject(p Obj) Obj {
	return fa.Compact(Obj{
		"id":                  fa.ID(p, "url"),
		"name":                fa.Str(p, "name"),
		"contact":             fa.Str(p, "contact_name"),
		"contact_id":          fa.ID(p, "contact"),
		"status":              fa.Str(p, "status"),
		"currency":            fa.Str(p, "currency"),
		"budget":              nonZero(fa.Get(p, "budget")),
		"budget_units":        fa.Str(p, "budget_units"),
		"normal_billing_rate": nonZero(fa.Get(p, "normal_billing_rate")),
		"billing_period":      fa.Str(p, "billing_period"),
		"hours_per_day":       fa.Get(p, "hours_per_day"),
		"starts_on":           fa.Str(p, "starts_on"),
		"ends_on":             fa.Str(p, "ends_on"),
		"po_reference":        fa.Str(p, "contract_po_reference"),
		"ir35":                fa.Bool(p, "is_ir35"),
	})
}

func summarizeTask(t Obj) Obj {
	return fa.Compact(Obj{
		"id":             fa.ID(t, "url"),
		"name":           fa.Str(t, "name"),
		"project_id":     fa.ID(t, "project"),
		"status":         fa.Str(t, "status"),
		"billable":       fa.Bool(t, "is_billable"),
		"billing_rate":   nonZero(fa.Get(t, "billing_rate")),
		"billing_period": fa.Str(t, "billing_period"),
		"currency":       fa.Str(t, "currency"),
	})
}

func summarizeTimeslip(t Obj) Obj {
	out := fa.Compact(Obj{
		"id":                   fa.ID(t, "url"),
		"dated_on":             fa.Str(t, "dated_on"),
		"hours":                fa.Get(t, "hours"),
		"user_id":              fa.ID(t, "user"),
		"project_id":           fa.ID(t, "project"),
		"task_id":              fa.ID(t, "task"),
		"comment":              fa.Str(t, "comment"),
		"billed_on_invoice_id": fa.ID(t, "billed_on_invoice"),
	})
	if timer, ok := t["timer"].(Obj); ok {
		out["timer_running_since"] = fa.Str(timer, "start_from")
	}
	return out
}

type projectFields struct {
	Name              string    `json:"name,omitempty" jsonschema:"Project name"`
	Status            string    `json:"status,omitempty" jsonschema:"Active (default), Completed, Cancelled or Hidden"`
	Currency          string    `json:"currency,omitempty" jsonschema:"ISO currency code (default: the company's currency)"`
	BudgetUnits       string    `json:"budget_units,omitempty" jsonschema:"Hours (default), Days or Monetary"`
	Budget            *Money    `json:"budget,omitempty" jsonschema:"Budget in budget_units (0 for none)"`
	NormalBillingRate *Money    `json:"normal_billing_rate,omitempty" jsonschema:"Default billing rate, per billing_period"`
	BillingPeriod     string    `json:"billing_period,omitempty" jsonschema:"hour or day"`
	HoursPerDay       *Quantity `json:"hours_per_day,omitempty" jsonschema:"Hours in a working day, such as 7.5"`
	StartsOn          Date      `json:"starts_on,omitempty" jsonschema:"Start date (YYYY-MM-DD)"`
	EndsOn            Date      `json:"ends_on,omitempty" jsonschema:"End date (YYYY-MM-DD)"`
	POReference       *string   `json:"contract_po_reference,omitempty" jsonschema:"Contract or purchase order reference"`
	IsIR35            *bool     `json:"is_ir35,omitempty" jsonschema:"Whether the contract is inside IR35"`
}

func (c *Context) projectBody(f projectFields) Obj {
	return set(Obj{}, "name", f.Name, "status", f.Status, "currency", f.Currency, "budget_units", f.BudgetUnits,
		"budget", f.Budget, "normal_billing_rate", f.NormalBillingRate, "billing_period", f.BillingPeriod,
		"hours_per_day", f.HoursPerDay, "starts_on", f.StartsOn, "ends_on", f.EndsOn,
		"contract_po_reference", f.POReference, "is_ir35", f.IsIR35)
}

// TimeslipInput is one block of time to record.
type TimeslipInput struct {
	DatedOn   Date     `json:"dated_on" jsonschema:"Date worked (YYYY-MM-DD)"`
	Hours     Quantity `json:"hours" jsonschema:"Hours worked, such as 7.5 (1h30m is 1.5)"`
	ProjectID int64    `json:"project_id" jsonschema:"Project (see freeagent_list_projects)"`
	TaskID    int64    `json:"task_id" jsonschema:"Task within the project (see freeagent_list_tasks)"`
	UserID    *int64   `json:"user_id,omitempty" jsonschema:"Who did the work (default: the logged-in user)"`
	Comment   string   `json:"comment,omitempty" jsonschema:"What was done"`
}

var projectEnums = map[string][]string{
	"status": {"Active", "Completed", "Cancelled", "Hidden"}, "budget_units": {"Hours", "Days", "Monetary"}, "billing_period": {"hour", "day"},
}

func registerProjects(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "projects", Name: "freeagent_list_projects", Title: "List projects",
		Description: "List projects: ID, name, customer, status, budget and billing rate. Time is tracked and invoices can be raised against projects.",
		Enums:       map[string][]string{"view": {"active", "completed", "cancelled", "hidden"}},
	}, func(ctx context.Context, a struct {
		View      string `json:"view,omitempty" jsonschema:"active, completed, cancelled or hidden (default: all)"`
		ContactID *int64 `json:"contact_id,omitempty" jsonschema:"Only this customer's projects"`
		PageArgs
		ListArgs
	}) (any, error) {
		q := fa.Query{"view": a.View, "contact": c.ref("contacts", a.ContactID)}
		return fetchPaged(ctx, cl, "/projects", q, "projects", a.PageArgs, a.ListArgs, summarizeProject)
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_get_project", Title: "Get project",
		Description: "Get one project with its budget, rates and dates. raw=true returns the API object.",
	}, func(ctx context.Context, a struct {
		ProjectID int64 `json:"project_id" jsonschema:"Project ID (see freeagent_list_projects)"`
		Raw       bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged"`
	}) (any, error) {
		p, err := c.getRecord(ctx, path("/projects/%d", a.ProjectID), "project")
		if err != nil || a.Raw {
			return p, err
		}
		return summarizeProject(p), nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_create_project", Title: "Create project",
		Description: "Create a project for a customer, with an optional budget and billing rate. Add tasks to it with freeagent_create_task before tracking time.",
		Gate:        Write, Enums: projectEnums,
	}, func(ctx context.Context, a struct {
		ContactID int64 `json:"contact_id" jsonschema:"The customer (see freeagent_list_contacts)"`
		projectFields
	}) (any, error) {
		if a.Name == "" {
			return nil, errors.New("give the project a name")
		}
		body := c.projectBody(a.projectFields)
		body["contact"] = c.url("contacts", a.ContactID)
		if _, ok := body["status"]; !ok {
			body["status"] = "Active"
		}
		if _, ok := body["budget_units"]; !ok {
			body["budget_units"] = "Hours"
		}
		if _, ok := body["currency"]; !ok {
			var co Obj
			if err := cl.Get(ctx, "/company", nil, &co); err == nil {
				body["currency"] = or(fa.Str(co, "company", "currency"), "GBP")
			}
		}
		p, err := c.create(ctx, "/projects", "project", nil, body)
		if err != nil {
			return nil, err
		}
		return summarizeProject(p), nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_update_project", Title: "Update project",
		Description: "Change a project, such as its status (mark it Completed), budget or billing rate. Only the fields you pass change.",
		Gate:        Write, Idempotent: true, Enums: projectEnums,
	}, func(ctx context.Context, a struct {
		ProjectID int64 `json:"project_id" jsonschema:"Project ID (see freeagent_list_projects)"`
		projectFields
	}) (any, error) {
		body := c.projectBody(a.projectFields)
		if len(body) == 0 {
			return nil, errors.New("nothing to change")
		}
		p, err := c.update(ctx, path("/projects/%d", a.ProjectID), "project", body)
		if err != nil {
			return nil, err
		}
		return summarizeProject(p), nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_list_tasks", Title: "List tasks",
		Description: "List tasks (the kinds of work time is tracked against, such as Development or Meetings), for one project or all, with billing rates.",
		Enums:       map[string][]string{"view": {"all", "active", "completed", "hidden"}},
	}, func(ctx context.Context, a struct {
		ProjectID *int64 `json:"project_id,omitempty" jsonschema:"Only this project's tasks"`
		View      string `json:"view,omitempty" jsonschema:"all (default), active, completed or hidden"`
		ListArgs
	}) (any, error) {
		items, _, err := fetchAll(ctx, cl, "/tasks", fa.Query{"project": c.ref("projects", a.ProjectID), "view": a.View}, "tasks")
		if err != nil {
			return nil, err
		}
		return a.result(mapItems(items, summarizeTask)), nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_create_task", Title: "Create task",
		Description: "Add a task to a project, optionally billable at a rate.",
		Gate:        Write,
		Enums:       map[string][]string{"billing_period": {"hour", "day"}},
	}, func(ctx context.Context, a struct {
		ProjectID     int64  `json:"project_id" jsonschema:"Project (see freeagent_list_projects)"`
		Name          string `json:"name" jsonschema:"Task name, such as Development"`
		IsBillable    *bool  `json:"is_billable,omitempty" jsonschema:"Whether time on it is billable (default true)"`
		BillingRate   *Money `json:"billing_rate,omitempty" jsonschema:"Billing rate per billing_period"`
		BillingPeriod string `json:"billing_period,omitempty" jsonschema:"hour or day"`
	}) (any, error) {
		if a.Name == "" {
			return nil, errors.New("give the task a name")
		}
		body := set(Obj{"name": a.Name}, "is_billable", a.IsBillable, "billing_rate", a.BillingRate, "billing_period", a.BillingPeriod)
		t, err := c.create(ctx, "/tasks", "task", fa.Query{"project": c.url("projects", a.ProjectID)}, body)
		if err != nil {
			return nil, err
		}
		return summarizeTask(t), nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_list_timeslips", Title: "List timeslips",
		Description: "List time tracked (timeslips): date, hours, who, project, task and comment, and whether it has been billed. Filter by dates, user, project or task; view=unbilled for time not yet invoiced, running for timers. Paged (up to 100 per page); use all=true to fetch every page.",
		Enums:       map[string][]string{"view": {"all", "unbilled", "running"}},
	}, func(ctx context.Context, a struct {
		FromDate  Date   `json:"from_date,omitempty" jsonschema:"On or after (YYYY-MM-DD)"`
		ToDate    Date   `json:"to_date,omitempty" jsonschema:"On or before (YYYY-MM-DD)"`
		View      string `json:"view,omitempty" jsonschema:"all (default), unbilled or running"`
		UserID    *int64 `json:"user_id,omitempty" jsonschema:"Only this user's time"`
		ProjectID *int64 `json:"project_id,omitempty" jsonschema:"Only time on this project"`
		TaskID    *int64 `json:"task_id,omitempty" jsonschema:"Only time on this task"`
		PageArgs
		ListArgs
	}) (any, error) {
		q := fa.Query{"from_date": a.FromDate, "to_date": a.ToDate, "view": a.View, "user": c.ref("users", a.UserID),
			"project": c.ref("projects", a.ProjectID), "task": c.ref("tasks", a.TaskID)}
		out, err := fetchPaged(ctx, cl, "/timeslips", q, "timeslips", a.PageArgs, a.ListArgs, summarizeTimeslip)
		if err != nil {
			return nil, err
		}
		var hours float64
		items, _ := out["items"].([]Obj)
		for _, t := range items {
			if h, ok := fa.Num(t, "hours"); ok {
				hours += h
			}
		}
		out["hours_returned"] = fa.Round(hours)
		return out, nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_create_timeslips", Title: "Record time",
		Description: "Record time worked on a project task, one or more timeslips at once (for example a week's timesheet).",
		Gate:        Write,
	}, func(ctx context.Context, a struct {
		Timeslips []TimeslipInput `json:"timeslips" jsonschema:"The time to record"`
	}) (any, error) {
		if len(a.Timeslips) == 0 {
			return nil, errors.New("give at least one timeslip")
		}
		me := ""
		var slips []Obj
		for _, t := range a.Timeslips {
			user := ""
			if t.UserID != nil {
				user = c.url("users", *t.UserID)
			} else {
				if me == "" {
					var res Obj
					if err := cl.Get(ctx, "/users/me", nil, &res); err != nil {
						return nil, fmt.Errorf("could not look up the logged-in user (pass user_id): %w", err)
					}
					me = fa.Str(res, "user", "url")
				}
				user = me
			}
			slips = append(slips, set(Obj{"dated_on": t.DatedOn, "hours": t.Hours, "project": c.url("projects", t.ProjectID),
				"task": c.url("tasks", t.TaskID), "user": user}, "comment", t.Comment))
		}
		var res Obj
		if err := cl.Post(ctx, "/timeslips", nil, Obj{"timeslips": slips}, &res); err != nil {
			return nil, err
		}
		created := fa.List(res, "timeslips")
		if t, ok := res["timeslip"].(Obj); ok {
			created = append(created, t)
		}
		return Obj{"created": mapItems(created, summarizeTimeslip)}, nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_update_timeslip", Title: "Update timeslip",
		Description: "Change a timeslip's date, hours, task or comment. Only the fields you pass change.",
		Gate:        Write, Idempotent: true,
	}, func(ctx context.Context, a struct {
		TimeslipID int64     `json:"timeslip_id" jsonschema:"Timeslip ID (see freeagent_list_timeslips)"`
		DatedOn    Date      `json:"dated_on,omitempty" jsonschema:"New date (YYYY-MM-DD)"`
		Hours      *Quantity `json:"hours,omitempty" jsonschema:"New hours"`
		TaskID     *int64    `json:"task_id,omitempty" jsonschema:"Move to this task"`
		Comment    *string   `json:"comment,omitempty" jsonschema:"New comment"`
	}) (any, error) {
		body := set(Obj{}, "dated_on", a.DatedOn, "hours", a.Hours, "task", c.ref("tasks", a.TaskID), "comment", a.Comment)
		if len(body) == 0 {
			return nil, errors.New("nothing to change")
		}
		t, err := c.update(ctx, path("/timeslips/%d", a.TimeslipID), "timeslip", body)
		if err != nil {
			return nil, err
		}
		return summarizeTimeslip(t), nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_timeslip_timer", Title: "Start or stop timer",
		Description: "Start or stop the timer on a timeslip. Stopping adds the elapsed time to its hours.",
		Gate:        Write, Enums: map[string][]string{"action": {"start", "stop"}},
	}, func(ctx context.Context, a struct {
		TimeslipID int64  `json:"timeslip_id" jsonschema:"Timeslip ID (see freeagent_list_timeslips)"`
		Action     string `json:"action" jsonschema:"start or stop"`
	}) (any, error) {
		var res Obj
		var err error
		switch a.Action {
		case "start":
			err = cl.Post(ctx, path("/timeslips/%d/timer", a.TimeslipID), nil, nil, &res)
		case "stop":
			err = cl.Delete(ctx, path("/timeslips/%d/timer", a.TimeslipID), nil, &res)
		default:
			return nil, errors.New("action must be start or stop")
		}
		if err != nil {
			return nil, err
		}
		if t, ok := res["timeslip"].(Obj); ok {
			return summarizeTimeslip(t), nil
		}
		return Obj{"timeslip_id": a.TimeslipID, "timer": a.Action}, nil
	})

	add(c, Def{
		Toolset: "projects", Name: "freeagent_delete_timeslip", Title: "Delete timeslip",
		Description: "Delete a timeslip.",
		Gate:        Delete,
	}, func(ctx context.Context, a struct {
		TimeslipID int64 `json:"timeslip_id" jsonschema:"Timeslip ID (see freeagent_list_timeslips)"`
	}) (any, error) {
		if err := c.remove(ctx, path("/timeslips/%d", a.TimeslipID)); err != nil {
			return nil, err
		}
		return Obj{"timeslip_id": a.TimeslipID, "deleted": true}, nil
	})
}
