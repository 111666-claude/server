import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogContentText from '@mui/material/DialogContentText';
import DialogTitle from '@mui/material/DialogTitle';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import {NumberField} from '../common/NumberField';
import React, {useState} from 'react';

interface IProps {
    fClose: (token: string | null) => void;
    fOnSubmit: (
        name: string,
        description: string,
        defaultPriority: number,
        retentionCount: number | null,
        retentionMaxBytes: number | null
    ) => Promise<string>;
}

// parseOptionalRetentionNumber turns an empty input into "unlimited" (null) and
// keeps only positive integers; the server repeats the validation.
const parseOptionalRetentionNumber = (raw: string): {value: number | null; invalid: boolean} => {
    const trimmed = raw.trim();
    if (trimmed === '') {
        return {value: null, invalid: false};
    }
    const value = Number(trimmed);
    if (!Number.isInteger(value) || value <= 0) {
        return {value: null, invalid: true};
    }
    return {value, invalid: false};
};

export const AddApplicationDialog = ({fClose, fOnSubmit}: IProps) => {
    const [name, setName] = useState('');
    const [description, setDescription] = useState('');
    const [defaultPriority, setDefaultPriority] = useState(0);
    const [retentionCount, setRetentionCount] = useState('');
    const [retentionMaxBytes, setRetentionMaxBytes] = useState('');

    const count = parseOptionalRetentionNumber(retentionCount);
    const maxBytes = parseOptionalRetentionNumber(retentionMaxBytes);
    const submitEnabled = name.length !== 0 && !count.invalid && !maxBytes.invalid;
    const submitAndNext = async () => {
        const token = await fOnSubmit(
            name,
            description,
            defaultPriority,
            count.value,
            maxBytes.value
        );
        fClose(token);
    };

    return (
        <Dialog
            open={true}
            onClose={() => fClose(null)}
            aria-labelledby="form-dialog-title"
            id="app-dialog">
            <DialogTitle id="form-dialog-title">Create an application</DialogTitle>
            <DialogContent>
                <DialogContentText>An application is allowed to send messages.</DialogContentText>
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
                <TextField
                    margin="dense"
                    className="description"
                    label="Short Description"
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                    fullWidth
                    multiline
                />
                <NumberField
                    margin="dense"
                    className="priority"
                    label="Default Priority"
                    value={defaultPriority}
                    onChange={(value) => setDefaultPriority(value)}
                    fullWidth
                />
                <TextField
                    margin="dense"
                    className="retention-count"
                    label="Message retention count"
                    type="number"
                    helperText={
                        count.invalid
                            ? 'Must be a positive integer'
                            : 'Keep only the newest N messages. Empty means unlimited.'
                    }
                    error={count.invalid}
                    value={retentionCount}
                    onChange={(e) => setRetentionCount(e.target.value)}
                    fullWidth
                />
                <TextField
                    margin="dense"
                    className="retention-max-bytes"
                    label="Message retention max total bytes"
                    type="number"
                    helperText={
                        maxBytes.invalid
                            ? 'Must be a positive integer'
                            : 'Delete oldest messages until the total body size fits. Empty means unlimited.'
                    }
                    error={maxBytes.invalid}
                    value={retentionMaxBytes}
                    onChange={(e) => setRetentionMaxBytes(e.target.value)}
                    fullWidth
                />
            </DialogContent>
            <DialogActions>
                <Button onClick={() => fClose(null)}>Cancel</Button>
                <Tooltip title={submitEnabled ? '' : 'name is required'}>
                    <div>
                        <Button
                            className="create"
                            disabled={!submitEnabled}
                            onClick={submitAndNext}
                            color="primary"
                            variant="contained">
                            Create
                        </Button>
                    </div>
                </Tooltip>
            </DialogActions>
        </Dialog>
    );
};
