import React, {useState} from 'react';
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogContentText from '@mui/material/DialogContentText';
import DialogTitle from '@mui/material/DialogTitle';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import {NumberField} from '../common/NumberField';
import {IQuietHours} from '../types';
import {
    defaultQuietHoursForm,
    QuietHoursFields,
    QuietHoursFormValue,
    toQuietHoursPayload,
} from './QuietHoursFields';

interface IProps {
    fClose: VoidFunction;
    fOnSubmit: (
        name: string,
        expiresAfterInactivitySeconds: number,
        quiet: IQuietHours
    ) => Promise<void>;
    initialName: string;
    initialExpiresAfterInactivitySeconds: number;
    initialQuiet?: IQuietHours;
}

const UpdateClientDialog = ({
    fClose,
    fOnSubmit,
    initialName = '',
    initialExpiresAfterInactivitySeconds,
    initialQuiet,
}: IProps) => {
    const [name, setName] = useState(initialName);
    const [expiresAfter, setExpiresAfter] = useState(initialExpiresAfterInactivitySeconds);
    const [quiet, setQuiet] = useState<QuietHoursFormValue>(defaultQuietHoursForm(initialQuiet));

    const submitEnabled = name.length !== 0;
    const submitAndClose = async () => {
        await fOnSubmit(
            name,
            Math.max(0, expiresAfter),
            toQuietHoursPayload(quiet)
        );
        fClose();
    };

    return (
        <Dialog open={true} onClose={fClose} aria-labelledby="form-dialog-title" id="client-dialog">
            <DialogTitle id="form-dialog-title">Update a Client</DialogTitle>
            <DialogContent>
                <DialogContentText>
                    A client manages messages, clients, applications and users (with admin
                    permissions).
                </DialogContentText>
                <TextField
                    autoFocus
                    margin="dense"
                    className="name"
                    label="Name *"
                    type="text"
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    fullWidth
                />
                <NumberField
                    margin="dense"
                    className="expires-after"
                    label="Expires after inactivity (seconds, 0 = never)"
                    value={expiresAfter}
                    onChange={(value) => setExpiresAfter(value)}
                    fullWidth
                />
                <QuietHoursFields value={quiet} onChange={setQuiet} />
            </DialogContent>
            <DialogActions>
                <Button onClick={fClose}>Cancel</Button>
                <Tooltip title={submitEnabled ? '' : 'name is required'}>
                    <div>
                        <Button
                            className="update"
                            disabled={!submitEnabled}
                            onClick={submitAndClose}
                            color="primary"
                            variant="contained">
                            Update
                        </Button>
                    </div>
                </Tooltip>
            </DialogActions>
        </Dialog>
    );
};

export default UpdateClientDialog;
